// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/kovidgoyal/kitty"
	"github.com/kovidgoyal/kitty/tools/cli"
	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

const ready_message = "ready"

func is_eof(err error) bool { return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) }

// Run a daemon until it is idle. started is called once clients can connect.
func serve(address Address, logger *log.Logger, started func(*daemon)) error {
	l, err := listen(address)
	if err != nil {
		return err
	}
	return serve_on(l, address, logger, started)
}

func serve_on(l *listener, address Address, logger *log.Logger, started func(*daemon)) error {
	d := new_daemon(address, logger)
	d.listener = l
	remove_abandoned_rc_sockets(address)
	return d.run(started)
}

func (d *daemon) run(started func(*daemon)) error {
	l := d.listener
	defer l.close()
	defer d.close_rc_sockets()
	defer close_shared_ssh_connections()
	go func() {
		for {
			conn, err := l.accept()
			if err != nil {
				return
			}
			if err = check_peer(conn); err != nil {
				d.log_refused_connection(err)
				_ = conn.Close()
			} else if !d.add_client(conn) {
				// the client starts a new daemon
				_ = conn.Close()
			}
		}
	}()
	// Not signal.Ignore(), as programs would inherit it
	sigs := d.signals
	signal.Notify(sigs, unix.SIGTERM, unix.SIGINT, unix.SIGHUP)
	defer signal.Stop(sigs)
	child_exited := make(chan os.Signal, 1)
	signal.Notify(child_exited, unix.SIGCHLD)
	defer signal.Stop(child_exited)
	d.reap_children() // when it replaced another daemon
	started(d)
	for {
		select {
		case <-child_exited:
			d.reap_children()
		case <-d.idle:
			return nil
		case s := <-sigs:
			if s != unix.SIGHUP {
				d.hangup_all()
				return nil
			}
		}
	}
}

// Where the daemon logs errors, including a crash
func open_log(address Address) (*os.File, error) {
	path, err := address.log_path()
	if err != nil {
		return nil, err
	}
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND|unix.O_NOFOLLOW, 0o600)
}

// The log was opened before this process became the daemon of the domain, so
// the previous daemon can have removed it while exiting. From now on, nothing else does.
func open_log_again_if_removed(address Address) error {
	path, err := address.log_path()
	if err != nil {
		return err
	}
	if st, err := os.Stderr.Stat(); err == nil && same_file(path, st) {
		return nil
	}
	f, err := open_log(address)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	// also for the trace of a crash
	return os.NewSyscallError("dup2", unix.Dup2(int(f.Fd()), unix.Stderr))
}

// Shut down the connections the ssh kitten shared between windows, as kitty
// does on exit, see cleanup_ssh_control_masters() in utils.py
func close_shared_ssh_connections() {
	pattern := strings.NewReplacer("{kitty_pid}", strconv.Itoa(os.Getpid()), "{ssh_placeholder}", "*").Replace(kitty.SSHControlMasterTemplate)
	paths, err := filepath.Glob(filepath.Join(utils.RuntimeDir(), pattern))
	if err != nil {
		return
	}
	var wg sync.WaitGroup
	for _, path := range paths {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = exec.CommandContext(ctx, "ssh", "-o", "ControlPath="+path, "-O", "exit", "kitty-unused-host-name").Run()
			_ = os.Remove(path)
		})
	}
	wg.Wait()
}

func serve_as_background_child(address Address) error {
	unix.CloseOnExec(ready_fd)
	ready := os.NewFile(ready_fd, "ready")
	l, err := listen(address)
	if err == nil {
		logger := log.New(os.Stderr, "", log.LstdFlags)
		if lerr := open_log_again_if_removed(address); lerr != nil {
			logger.Printf("Failed to open the log again with error: %s", lerr)
		}
		err = serve_on(l, address, logger, func(*daemon) {
			_, _ = ready.WriteString(ready_message)
			_ = ready.Close()
			ready = nil
		})
	}
	if ready != nil {
		if err != nil {
			_, _ = ready.WriteString(err.Error())
		}
		_ = ready.Close()
	}
	return err
}

// Must be called only while this process is the daemon of the domain
func remove_empty_log(address Address) {
	if path, err := address.log_path(); err == nil {
		if st, err := os.Lstat(path); err == nil && st.Size() == 0 {
			_ = os.Remove(path)
		}
	}
}

func (a Address) log_path() (string, error) {
	dir, err := sockets_dir()
	if err != nil {
		return "", err
	}
	if a.Scheme == "local" {
		path, err := a.socket_path()
		return path + ".log", err
	}
	return filepath.Join(dir, a.hash()+".log"), nil
}

type serve_options struct {
	Background, BackgroundChild bool
	RestoreFrom                 int
	CheckRestore                bool
}

// Used by tests, so that they do not have to wait for the daemon to exit
const idle_timeout_env_var = "KITTY_DOMAIN_IDLE_TIMEOUT"

func run_serve(args []string, opts *serve_options) (rc int, err error) {
	if len(args) > 1 {
		return 1, fmt.Errorf("Only a single address can be specified")
	}
	address, err := resolve_address(strings.Join(args, ""))
	if err != nil {
		return 1, err
	}
	if x := os.Getenv(idle_timeout_env_var); x != "" {
		if idle_timeout, err = time.ParseDuration(x); err != nil {
			return 1, fmt.Errorf("Invalid value for %s: %w", idle_timeout_env_var, err)
		}
	}
	switch {
	case opts.RestoreFrom > 2:
		err = run_restored(address, opts.RestoreFrom, opts.CheckRestore)
	case opts.BackgroundChild:
		err = serve_as_background_child(address)
	case opts.Background:
		var c *Client
		if c, err = ConnectOrStart(address); err == nil {
			defer func() { _ = c.Close() }()
			var path string
			if path, err = address.socket_path(); err == nil {
				err = json.NewEncoder(os.Stdout).Encode(map[string]any{"address": address.String(), "pid": c.Daemon.Pid, "socket": path, "started": c.Started})
			}
		}
	default:
		err = serve(address, log.New(os.Stderr, "", log.LstdFlags), func(*daemon) {})
	}
	if err != nil {
		return 1, err
	}
	return 0, nil
}

func EntryPoint(root *cli.Command) {
	parent := root.AddSubCommand(&cli.Command{
		Name:                 "domain",
		Usage:                "command ...",
		ShortDescription:     "Manage the domains in which programs keep running when kitty quits",
		HelpText:             "Manage domains, which are used to run programs that keep running when kitty quits. See :doc:`the documentation </kittens/daemon>` for details.",
		SubCommandIsOptional: false,
		Run: func(cmd *cli.Command, args []string) (int, error) {
			cmd.ShowHelp()
			return 1, nil
		},
	})
	ls := parent.AddSubCommand(&cli.Command{
		Name:             "ls",
		Usage:            "[options] [domain ...]",
		ShortDescription: "List the running domains and their windows",
		HelpText:         "List the specified domains and the windows in them. Domains are either aliases from :file:`domains.conf` or addresses. By default, all the domains running on this computer are listed, along with those on other computers or in containers in which kitty left programs running. The latter are not connected to, unless specified.",
		Run: func(cmd *cli.Command, args []string) (int, error) {
			opts := &ls_options{}
			if err := cmd.GetOptionValues(opts); err != nil {
				return 1, err
			}
			return run_ls(args, opts)
		},
	})
	ls.Add(cli.OptionSpec{
		Name:    "--output-format",
		Type:    "choices",
		Choices: "text, json",
		Default: "text",
		Help:    "The format of the output, either text for humans or JSON.",
	})
	ls.Add(cli.OptionSpec{
		Name: "--with-layouts",
		Type: "bool-set",
		Help: "!",
	})
	add_connect_command(parent)
	kill := parent.AddSubCommand(&cli.Command{
		Name:             "kill",
		Usage:            "[options] domain",
		ShortDescription: "End the programs in a domain",
		HelpText:         "End all the programs in the specified domain and close their windows, even if they are being used by kitty. The domain is either an alias from :file:`domains.conf` or an address. The daemon of the domain exits when it has no windows left and kitty is not connected to it.",
		Run: func(cmd *cli.Command, args []string) (int, error) {
			opts := &kill_options{}
			if err := cmd.GetOptionValues(opts); err != nil {
				return 1, err
			}
			return run_kill(args, opts)
		},
	})
	kill.Add(cli.OptionSpec{
		Name: "--window",
		Type: "list",
		Help: "End only the program in the window with this id, as shown by :code:`kitten domain ls`. The start of the id is enough, if no other window has the same start. Can be specified multiple times.",
	})
	parent.AddSubCommand(&cli.Command{
		Name:             "upgrade",
		Usage:            "[domain ...]",
		ShortDescription: "Make running domains use this version of kitty",
		HelpText:         "Replace the daemons of the specified domains, by default all that are running on this computer, with the one from this version of kitty. The programs in them keep running and kitty connects to them again automatically. This is normally not needed, as it is done when a newer version of kitty connects to a domain that nothing else is connected to.",
		Run:              func(cmd *cli.Command, args []string) (int, error) { return run_upgrade(args) },
	})
	parent.AddSubCommand(&cli.Command{
		Name:             "forget",
		Usage:            "domain",
		ShortDescription: "Forget a domain on another computer or in a container",
		HelpText:         "Domains on other computers or in containers in which kitty left programs running are remembered, so that they can be offered when connecting to domains. This makes kitty forget such a domain, for example, because the computer no longer exists. The programs in the domain are not affected, except that windows created using :option:`launch --allow-remote-control` can no longer use remote control, once kitty connects to them again. This also works for domains on this computer that have such windows. The domain is either an alias from :file:`domains.conf` or an address.",
		Run:              func(cmd *cli.Command, args []string) (int, error) { return run_forget(args) },
	})
	sc := parent.AddSubCommand(&cli.Command{
		Name:             "serve",
		Usage:            "[address]",
		ShortDescription: "Run the daemon of a domain",
		HelpText:         "Run the daemon of the domain with the specified name or address, which defaults to :code:`local:`. This is not normally needed, as kitty runs it when it is needed. The daemon exits when it has no windows and nothing is connected to it.",
		Run: func(cmd *cli.Command, args []string) (int, error) {
			opts := &serve_options{}
			if err := cmd.GetOptionValues(opts); err != nil {
				return 1, err
			}
			return run_serve(args, opts)
		},
	})
	sc.Add(cli.OptionSpec{
		Name: "--background",
		Type: "bool-set",
		Help: "Run the daemon in the background, unless it is already running. Prints out its socket and pid as JSON.",
	})
	sc.Add(cli.OptionSpec{
		Name: "--background-child",
		Type: "bool-set",
		Help: "!",
	})
	// These are used by daemons of other versions, see upgrade.go, so they cannot be changed
	sc.Add(cli.OptionSpec{
		Name:    "--restore-from",
		Type:    "int",
		Default: "-1",
		Help:    "!",
	})
	sc.Add(cli.OptionSpec{
		Name: "--check-restore",
		Type: "bool-set",
		Help: "!",
	})
	cc := parent.AddSubCommand(&cli.Command{
		Name:             "connector",
		Usage:            "address",
		ShortDescription: "Used by kitty to connect to domains on other computers or in containers",
		HelpText:         "Connect kitty to the :code:`kitten domain bridge` that is run on the other computer, using ssh, or in the container.",
		Hidden:           true,
		Run: func(cmd *cli.Command, args []string) (int, error) {
			opts := &connector_options{}
			if err := cmd.GetOptionValues(opts); err != nil {
				return 1, err
			}
			return run_connector_command(args, opts)
		},
	})
	cc.Add(cli.OptionSpec{
		Name:    "--control-fd",
		Type:    "int",
		Default: "-1",
		Help:    "The file descriptor of a socket on which kitty talks to the daemon.",
	})
	cc.Add(cli.OptionSpec{
		Name:    "--prompt-fd",
		Type:    "int",
		Default: "-1",
		Help:    "The file descriptor of a socket for a window that is the terminal of ssh.",
	})
	cc.Add(cli.OptionSpec{
		Name: "--interactive",
		Type: "bool-set",
		Help: "Whether the user can be asked for passwords and the like. If not, and ssh asks for them, the connection fails.",
	})
	domain_name_option := cli.OptionSpec{
		Name: "--domain-name",
		Type: "list",
		Help: "An alias of the domain, for matching in :file:`domains.conf`.",
	}
	cc.Add(domain_name_option)
	colors := parent.AddSubCommand(&cli.Command{
		Name:             "colors",
		Usage:            "address",
		ShortDescription: "Used by kitty to get the colors of a domain from domains.conf",
		HelpText:         "Output the colors of the domain with the specified address, as JSON.",
		Hidden:           true,
		Run: func(cmd *cli.Command, args []string) (int, error) {
			opts := &colors_options{}
			if err := cmd.GetOptionValues(opts); err != nil {
				return 1, err
			}
			return run_colors_command(args, opts.DomainName)
		},
	})
	colors.Add(domain_name_option)
	settings := parent.AddSubCommand(&cli.Command{
		Name:             "settings",
		Usage:            "address",
		ShortDescription: "Used by kitty to get the settings for programs from domains.conf",
		HelpText:         "Output the settings for programs in the domain with the specified address, as JSON.",
		Hidden:           true,
		Run: func(cmd *cli.Command, args []string) (int, error) {
			opts := &colors_options{}
			if err := cmd.GetOptionValues(opts); err != nil {
				return 1, err
			}
			return run_settings_command(args, opts.DomainName)
		},
	})
	settings.Add(domain_name_option)
	bridge := parent.AddSubCommand(&cli.Command{
		Name:             "bridge",
		Usage:            "[address]",
		ShortDescription: "Used by kitty to connect to domains on this computer from other computers",
		HelpText:         "Connect the :code:`kitten domain connector` at the other end of STDIN and STDOUT to a domain on this computer.",
		Hidden:           true,
		Run: func(cmd *cli.Command, args []string) (int, error) {
			opts := &struct{ CheckKitten string }{}
			if err := cmd.GetOptionValues(opts); err != nil {
				return 1, err
			}
			if opts.CheckKitten != "" {
				if err := check_kitten(opts.CheckKitten); err != nil {
					return 1, err
				}
				return 0, nil
			}
			return run_bridge_command(args)
		},
	})
	bridge.Add(cli.OptionSpec{
		Name: "--check-kitten",
		Help: "Only check that the kitten at the specified path, which must be the one that is running, can be used in a container.",
	})
}
