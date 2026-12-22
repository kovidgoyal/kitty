// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/kovidgoyal/kitty/tools/cli/markup"
	"github.com/kovidgoyal/kitty/tools/config"
	"github.com/kovidgoyal/kitty/tools/tty"
	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

// The session used by kitty, see DEFAULT_SESSION in domains.py
const default_session = "default"

const (
	lock_suffix = ".lock"
	// Files with the addresses of the unix: domains that are running, whose lock files can be anywhere
	registration_suffix = ".unix"
	// How much of the uids of windows is shown
	short_uid_length = 8
)

func (a Address) registration_path() (string, error) {
	dir, err := sockets_dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, a.hash()+registration_suffix), nil
}

// The names of domains from kitty.conf. Invalid ones are ignored, as kitty reports them.
func configured_domains() (map[string]Address, error) {
	ans := make(map[string]Address)
	err := config.ReadKittyConfig(func(key, val string) error {
		if key == "domain" {
			name, spec, _ := strings.Cut(strings.TrimSpace(val), " ")
			if spec = strings.TrimSpace(spec); spec != "" {
				if a, err := ParseAddress(spec); err == nil {
					ans[name] = a
				}
			}
		}
		return nil
	})
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	return ans, err
}

func resolve_address(name_or_address string) (Address, error) {
	if name_or_address != "" && !strings.Contains(name_or_address, ":") {
		names, err := configured_domains()
		if err != nil {
			return Address{}, err
		}
		if a, found := names[name_or_address]; found {
			return a, nil
		}
		return Address{}, fmt.Errorf("%#v is neither the name of a domain from kitty.conf nor an address, which starts with local: or unix:", name_or_address)
	}
	return ParseAddress(name_or_address)
}

// The addresses of the domains that could be running on this computer
func registered_domains() (ans []Address, err error) {
	dir, err := sockets_dir()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), lock_suffix) || strings.HasSuffix(e.Name(), registration_suffix) {
			var info lock_info
			// a file can be removed or still be empty when a daemon is exiting or starting
			if data, err := os.ReadFile(filepath.Join(dir, e.Name())); err == nil && json.Unmarshal(data, &info) == nil && info.Address != "" {
				if a, err := ParseAddress(info.Address); err == nil {
					ans = append(ans, a)
				}
			}
		}
	}
	return
}

type DomainInfo struct {
	Address string `json:"address"`
	// The names it has in kitty.conf
	Names    []string      `json:"names"`
	Pid      int           `json:"pid"`
	Sessions []SessionInfo `json:"sessions"`
}

func domain_info(address Address, with_layouts bool) (ans DomainInfo, err error) {
	c, err := Connect(address)
	if err != nil {
		return
	}
	defer func() { _ = c.Close() }()
	var l ListResult
	if err = c.Request("list", nil, &l); err != nil {
		return
	}
	if with_layouts && slices.Contains(c.Daemon.Features, feature_layouts) {
		for i := range l.Sessions {
			var r GetLayoutsResult
			if err = c.Request("get-layouts", GetLayoutsArgs{l.Sessions[i].Name}, &r); err != nil {
				return
			}
			l.Sessions[i].Layouts = r.Layouts
		}
	}
	return DomainInfo{Address: address.String(), Names: []string{}, Pid: c.Daemon.Pid, Sessions: l.Sessions}, nil
}

// The domains that are running, with problems communicating with any of them in errs
func running_domains(with_layouts bool) (ans []DomainInfo, errs []error) {
	ans = []DomainInfo{}
	names, err := configured_domains()
	if err != nil {
		errs = append(errs, err)
	}
	addresses, err := registered_domains()
	if err != nil {
		errs = append(errs, err)
	}
	for _, a := range names {
		addresses = append(addresses, a)
	}
	slices.SortFunc(addresses, func(a, b Address) int { return strings.Compare(a.String(), b.String()) })
	for _, a := range slices.Compact(addresses) {
		info, err := domain_info(a, with_layouts)
		if err != nil {
			// what is left behind by a daemon that crashed or by one on another
			// computer that shares the home directory is not removed, as it can be either
			if !is_not_running(err) {
				errs = append(errs, fmt.Errorf("Failed to list the domain %s with error: %w", a, err))
			}
			continue
		}
		for name, q := range names {
			if q == a {
				info.Names = append(info.Names, name)
			}
		}
		slices.Sort(info.Names)
		ans = append(ans, info)
	}
	return
}

func printable(x string) string {
	return strings.Map(func(r rune) rune { return utils.IfElse(unicode.IsPrint(r), r, -1) }, x)
}

func short_uid(uid string) string { return uid[:min(len(uid), short_uid_length)] }

func format_domains(w io.Writer, domains []DomainInfo, ctx *markup.Context) {
	for i, d := range domains {
		if i > 0 {
			fmt.Fprintln(w)
		}
		fmt.Fprint(w, ctx.Title(d.Address))
		if len(d.Names) > 0 {
			fmt.Fprintf(w, " (%s)", strings.Join(d.Names, ", "))
		}
		fmt.Fprintln(w)
		for _, s := range d.Sessions {
			if s.Name != default_session {
				fmt.Fprintf(w, "  Session: %s\n", s.Name)
			}
			if s.ControlledBy > 0 {
				fmt.Fprintf(w, "  %s\n", ctx.Dim(fmt.Sprintf("used by the kitty with pid: %d", s.ControlledBy)))
			}
			for _, x := range s.Windows {
				title := printable(x.Title)
				if title == "" {
					title = printable(strings.Join(x.Argv, " "))
				}
				fmt.Fprintf(w, "  %s  %s", ctx.Green(short_uid(x.Uid)), title)
				switch {
				case x.ExitStatus != nil && *x.ExitStatus >= 0:
					fmt.Fprintf(w, "  %s", ctx.Yellow(fmt.Sprintf("ended with exit code: %d", *x.ExitStatus)))
				case x.ExitStatus != nil:
					fmt.Fprintf(w, "  %s", ctx.Yellow("ended"))
				case !x.Attached:
					fmt.Fprintf(w, "  %s", ctx.Yellow("detached"))
				}
				fmt.Fprintln(w)
			}
		}
		if len(d.Sessions) == 0 {
			fmt.Fprintln(w, "  "+ctx.Dim("no windows"))
		}
	}
}

type ls_options struct {
	OutputFormat string
	WithLayouts  bool
}

func run_ls(args []string, opts *ls_options) (rc int, err error) {
	if len(args) > 0 {
		return 1, fmt.Errorf("Unexpected arguments: %s", strings.Join(args, " "))
	}
	domains, errs := running_domains(opts.WithLayouts)
	if opts.OutputFormat == "json" {
		e := json.NewEncoder(os.Stdout)
		e.SetIndent("", "  ")
		err = e.Encode(domains)
	} else {
		format_domains(os.Stdout, domains, markup.New(tty.IsTerminal(os.Stdout.Fd())))
	}
	return utils.IfElse(err != nil || len(errs) > 0, 1, 0), errors.Join(append(errs, err)...)
}

// How long to wait for programs to end
var kill_timeout = 10 * time.Second

// End the programs in the windows whose uids start with one of prefixes, or
// all programs if there are none, returning once the windows are gone
func kill_windows(address Address, prefixes []string) error {
	c, err := Connect(address)
	if err != nil {
		if is_not_running(err) {
			return fmt.Errorf("The domain %s is not running", address)
		}
		return err
	}
	defer func() { _ = c.Close() }()
	list := func() (ans []string, err error) {
		var l ListResult
		err = c.Request("list", nil, &l)
		for _, s := range l.Sessions {
			for _, w := range s.Windows {
				ans = append(ans, w.Uid)
			}
		}
		return
	}
	uids, err := list()
	if err != nil {
		return err
	}
	if len(prefixes) > 0 {
		var selected []string
		for _, p := range prefixes {
			matches := utils.Filter(uids, func(x string) bool { return p != "" && strings.HasPrefix(x, strings.ToUpper(p)) })
			switch len(matches) {
			case 0:
				return fmt.Errorf("The domain %s has no window with the id: %#v", address, p)
			case 1:
				selected = append(selected, matches[0])
			default:
				return fmt.Errorf("The domain %s has %d windows with ids that start with: %#v", address, len(matches), p)
			}
		}
		uids = selected
	}
	for _, uid := range uids {
		// the program can have ended just now
		if err := c.Request("kill", WindowArgs{uid}, nil); err != nil && !is_no_such_window(err) {
			return err
		}
	}
	for deadline := time.Now().Add(kill_timeout); ; time.Sleep(10 * time.Millisecond) {
		current, err := list()
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(current, func(x string) bool { return slices.Contains(uids, x) }) {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("Timed out waiting for the windows in the domain %s to close", address)
		}
	}
}

func is_no_such_window(err error) bool {
	pe, ok := errors.AsType[*ProtocolError](err)
	return ok && pe.Code == err_no_such_window
}

type kill_options struct {
	Window []string
}

func run_kill(args []string, opts *kill_options) (rc int, err error) {
	if len(args) != 1 {
		return 1, fmt.Errorf("Exactly one domain must be specified")
	}
	address, err := resolve_address(args[0])
	if err == nil {
		err = kill_windows(address, opts.Window)
	}
	return utils.IfElse(err == nil, 0, 1), err
}
