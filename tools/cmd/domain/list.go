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
	"github.com/kovidgoyal/kitty/tools/utils/shlex"

	"golang.org/x/sys/unix"
)

var _ = fmt.Print

// The group used by kitty, see DEFAULT_GROUP in domains.py
const default_group = "default"

const (
	lock_suffix = ".lock"
	// Files with the addresses of the unix: domains that are running, whose lock files can be anywhere
	registration_suffix = ".unix"
	// Files with the addresses of domains on other computers and in containers, created by kitty, see remember() in domains.py
	remembered_suffix = ".ssh"
	// Files with the windows that can use remote control, created by kitty, see grant_remote_control() in domains.py
	remote_control_grant_suffix = ".remote-control"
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

type named_domain struct {
	address Address
	// Whether all windows in it can use remote control
	allows_remote_control bool
}

// Parse the value of the domain option, must match domain() in options/utils.py
func parse_domain_option(val string) (name string, ans named_domain, err error) {
	rest := strings.TrimSpace(val)
	for strings.HasPrefix(rest, "--") {
		var flag string
		flag, rest, _ = strings.Cut(rest, " ")
		if flag != "--allow-remote-control" {
			return "", ans, fmt.Errorf("Unknown flag for a domain: %s", flag)
		}
		ans.allows_remote_control, rest = true, strings.TrimSpace(rest)
	}
	name, spec, _ := strings.Cut(rest, " ")
	if spec = strings.TrimSpace(spec); spec == "" {
		return "", ans, fmt.Errorf("The domain %s has no address", name)
	}
	if strings.Contains(name, ":") || name == "." || name == "!" {
		return "", ans, fmt.Errorf("%s cannot be used as the name of a domain", name)
	}
	ans.address, err = ParseAddress(spec)
	return
}

// The names of domains from kitty.conf. Invalid ones are ignored, as kitty reports them.
func configured_domains() (map[string]named_domain, error) {
	ans := make(map[string]named_domain)
	err := config.ReadKittyConfig(func(key, val string) error {
		if key == "domain" {
			if name, d, err := parse_domain_option(val); err == nil {
				ans[name] = d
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
			return a.address, nil
		}
		return Address{}, fmt.Errorf("%#v is neither the name of a domain from kitty.conf nor an address, which starts with %s", name_or_address, address_prefixes)
	}
	return ParseAddress(name_or_address)
}

// The addresses in the files with one of the suffixes, in the directory with the sockets, by path
func addresses_in_files(suffixes ...string) (ans map[string]Address, err error) {
	dir, err := sockets_dir()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	ans = make(map[string]Address)
	for _, e := range entries {
		if slices.ContainsFunc(suffixes, func(s string) bool { return strings.HasSuffix(e.Name(), s) }) {
			path := filepath.Join(dir, e.Name())
			var info lock_info
			// a file can be removed or still be empty when a daemon is exiting or starting
			if data, err := os.ReadFile(path); err == nil && json.Unmarshal(data, &info) == nil && info.Address != "" {
				if a, err := ParseAddress(info.Address); err == nil {
					ans[path] = a
				}
			}
		}
	}
	return
}

// The addresses of the domains that could be running on this computer
func registered_domains() ([]Address, error) {
	ans, err := addresses_in_files(lock_suffix, registration_suffix)
	return utils.Values(ans), err
}

// The domains on other computers in which kitty left programs running
func remembered_domains() ([]Address, error) {
	ans, err := addresses_in_files(remembered_suffix)
	return utils.Values(ans), err
}

type remote_control_grant struct {
	Address string `json:"address"`
	Uid     string `json:"uid"`
	path    string
}

// The files that allow windows in domains to use remote control when kitty
// connects to them again. The ones that are not valid, which kitty ignores, have no address.
func all_remote_control_grants() (ans []remote_control_grant, err error) {
	dir, err := sockets_dir()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), remote_control_grant_suffix) {
			continue
		}
		path := filepath.Join(dir, e.Name())
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue // the window was closed just now
		}
		if err != nil {
			return nil, err
		}
		grant := remote_control_grant{}
		if json.Unmarshal(data, &grant) != nil || grant.Uid == "" {
			grant = remote_control_grant{}
		}
		grant.path = path
		ans = append(ans, grant)
	}
	return ans, nil
}

// The files for the windows in the domain, by the uid of the window
func remote_control_grants(address Address) (map[string]string, error) {
	grants, err := all_remote_control_grants()
	if err != nil {
		return nil, err
	}
	ans := make(map[string]string)
	for _, g := range grants {
		if g.Address == address.String() {
			ans[g.Uid] = g.path
		}
	}
	return ans, nil
}

func remove_if_exists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// How old files that could still be being written have to be to be removed
const min_age_of_abandoned_files = 24 * time.Hour

// Remove what is left behind when kitty, a daemon or the computer it is on crashes:
// the records of windows in domains that are certain to be gone and incomplete files.
func remove_unused_remote_control_grants() error {
	// The order matters, as domains are running and remembered before the windows in them are recorded
	grants, err := all_remote_control_grants()
	if err != nil {
		return err
	}
	remembered, err := remembered_domains()
	if err != nil {
		return err
	}
	var errs []error
	remove_if_old := func(path string) {
		if st, err := os.Lstat(path); err == nil && time.Since(st.ModTime()) > min_age_of_abandoned_files {
			errs = append(errs, remove_if_exists(path))
		}
	}
	is_gone := make(map[string]bool)
	for _, g := range grants {
		address, err := ParseAddress(g.Address)
		if g.Address == "" || err != nil {
			remove_if_old(g.path)
			continue
		}
		gone, checked := is_gone[g.Address]
		if !checked {
			if address.is_remote() {
				gone = !slices.Contains(remembered, address)
			} else {
				c, err := Connect(address)
				if err == nil {
					_ = c.Close()
				}
				// other errors can mean that it is just being replaced by a newer version
				gone = errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ECONNREFUSED)
			}
			is_gone[g.Address] = gone
		}
		if gone {
			errs = append(errs, remove_if_exists(g.path))
		}
	}
	dir, err := sockets_dir()
	if err != nil {
		return err
	}
	// see atomic_save() in config.py
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "tmp") && strings.HasSuffix(e.Name(), ".tmp") {
			remove_if_old(filepath.Join(dir, e.Name()))
		}
	}
	return errors.Join(errs...)
}

// Stop allowing the windows selected by filter to use remote control, returning how many there were
func revoke_remote_control(address Address, filter func(uid string) bool) (count int, err error) {
	grants, err := remote_control_grants(address)
	if err != nil {
		return 0, err
	}
	for uid, path := range grants {
		if filter(uid) {
			if err = remove_if_exists(path); err != nil {
				return count, err
			}
			count++
		}
	}
	return count, nil
}

func forget_domain(address Address) error {
	num_revoked, err := revoke_remote_control(address, func(string) bool { return true })
	if err != nil {
		return err
	}
	paths, err := addresses_in_files(remembered_suffix)
	if err != nil {
		return err
	}
	found := num_revoked > 0
	for path, a := range paths {
		if a == address {
			found = true
			if err = os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	if !found {
		return fmt.Errorf("The domain %s is not remembered, only domains on other computers or in containers in which programs were left running are", address)
	}
	return nil
}

type DomainInfo struct {
	Address string `json:"address"`
	// The names it has in kitty.conf
	Names  []string    `json:"names"`
	Pid    int         `json:"pid"`
	Groups []GroupInfo `json:"groups"`
	// It is on another computer and kitty left programs running in it, which
	// can have ended since. It was not connected to, as that can need a password.
	IsRemembered bool `json:"is_remembered,omitempty"`
	// Whether kitty.conf on this computer allows all its windows to use remote control
	AllowsRemoteControl bool `json:"allows_remote_control,omitempty"`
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
	grants, err := remote_control_grants(address)
	if err != nil {
		return
	}
	for _, g := range l.Groups {
		for i := range g.Windows {
			// not what the daemon says
			_, g.Windows[i].AllowsRemoteControl = grants[g.Windows[i].Uid]
		}
	}
	if with_layouts && slices.Contains(c.Daemon.Features, feature_layouts) {
		for i := range l.Groups {
			var r GetLayoutsResult
			if err = c.Request("get-layouts", GetLayoutsArgs{l.Groups[i].Name}, &r); err != nil {
				return
			}
			l.Groups[i].Layouts = r.Layouts
		}
	}
	return DomainInfo{Address: address.String(), Names: []string{}, Pid: c.Daemon.Pid, Groups: l.Groups}, nil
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
	for _, d := range names {
		if !d.address.is_remote() {
			addresses = append(addresses, d.address)
		}
	}
	remembered, err := remembered_domains()
	if err != nil {
		errs = append(errs, err)
	}
	infos, info_errs := list_domains(append(addresses, remembered...), names, func(a Address) (DomainInfo, error) {
		if a.is_remote() {
			if a.is_container_gone() {
				if err := forget_domain(a); err != nil {
					return DomainInfo{}, err
				}
				return DomainInfo{}, os.ErrNotExist
			}
			return DomainInfo{Address: a.String(), Names: []string{}, Groups: []GroupInfo{}, IsRemembered: true}, nil
		}
		return domain_info(a, with_layouts)
	})
	if err := remove_unused_remote_control_grants(); err != nil {
		errs = append(errs, fmt.Errorf("Failed to remove unused files with error: %w", err))
	}
	return append(ans, infos...), append(errs, info_errs...)
}

func list_domains(addresses []Address, names map[string]named_domain, get_info func(Address) (DomainInfo, error)) (ans []DomainInfo, errs []error) {
	slices.SortFunc(addresses, func(a, b Address) int { return strings.Compare(a.String(), b.String()) })
	for _, a := range slices.Compact(addresses) {
		info, err := get_info(a)
		if err != nil {
			// what is left behind by a daemon that crashed or by one on another
			// computer that shares the home directory is not removed, as it can be either
			if !is_not_running(err) {
				errs = append(errs, fmt.Errorf("Failed to list the domain %s with error: %w", a, err))
			}
			continue
		}
		for name, q := range names {
			if q.address == a {
				info.Names = append(info.Names, name)
				info.AllowsRemoteControl = info.AllowsRemoteControl || q.allows_remote_control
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
		if d.AllowsRemoteControl {
			fmt.Fprintf(w, "  %s", ctx.Yellow("all windows can use remote control"))
		}
		fmt.Fprintln(w)
		if d.IsRemembered {
			fmt.Fprintf(w, "  %s\n", ctx.Dim("not connected, to see what is running in it use: kitten domain ls "+shlex.Quote(d.Address)))
			continue
		}
		for _, s := range d.Groups {
			if s.Name != default_group {
				fmt.Fprintf(w, "  Group: %s\n", printable(s.Name))
			}
			if s.ControlledBy > 0 {
				fmt.Fprintf(w, "  %s\n", ctx.Dim(fmt.Sprintf("used by the kitty with pid: %d", s.ControlledBy)))
			}
			for _, x := range s.Windows {
				title := printable(x.Title)
				if title == "" {
					title = printable(strings.Join(x.Argv, " "))
				}
				fmt.Fprintf(w, "  %s  %s", ctx.Green(printable(short_uid(x.Uid))), title)
				switch {
				case x.ExitStatus != nil && *x.ExitStatus >= 0:
					fmt.Fprintf(w, "  %s", ctx.Yellow(fmt.Sprintf("ended with exit code: %d", *x.ExitStatus)))
				case x.ExitStatus != nil:
					fmt.Fprintf(w, "  %s", ctx.Yellow("ended"))
				case !x.Attached:
					fmt.Fprintf(w, "  %s", ctx.Yellow("detached"))
				}
				if x.AllowsRemoteControl {
					fmt.Fprintf(w, "  %s", ctx.Yellow("can use remote control"))
				}
				fmt.Fprintln(w)
			}
		}
		if len(d.Groups) == 0 {
			fmt.Fprintln(w, "  "+ctx.Dim("no windows"))
		}
	}
}

type ls_options struct {
	OutputFormat string
	WithLayouts  bool
}

func run_ls(args []string, opts *ls_options) (rc int, err error) {
	var domains []DomainInfo
	var errs []error
	if len(args) == 0 {
		domains, errs = running_domains(opts.WithLayouts)
	} else {
		if domains, errs, err = specified_domains(args, opts.WithLayouts); err != nil {
			return 1, err
		}
	}
	if opts.OutputFormat == "json" {
		e := json.NewEncoder(os.Stdout)
		e.SetIndent("", "  ")
		err = e.Encode(domains)
	} else {
		format_domains(os.Stdout, domains, markup.New(tty.IsTerminal(os.Stdout.Fd())))
	}
	return utils.IfElse(err != nil || len(errs) > 0, 1, 0), errors.Join(append(errs, err)...)
}

// These are connected to even if they are on other computers
func specified_domains(args []string, with_layouts bool) (ans []DomainInfo, errs []error, err error) {
	names, err := configured_domains()
	if err != nil {
		return nil, nil, err
	}
	addresses := make([]Address, len(args))
	for i, x := range args {
		if addresses[i], err = resolve_address(x); err != nil {
			return nil, nil, err
		}
	}
	ans, errs = list_domains(addresses, names, func(a Address) (DomainInfo, error) { return domain_info(a, with_layouts) })
	return append([]DomainInfo{}, ans...), errs, nil
}

func run_forget(args []string) (rc int, err error) {
	if len(args) != 1 {
		return 1, fmt.Errorf("Exactly one domain must be specified")
	}
	address, err := resolve_address(args[0])
	if err == nil {
		err = forget_domain(address)
	}
	return utils.IfElse(err == nil, 0, 1), err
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
		for _, s := range l.Groups {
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
			_, err = revoke_remote_control(address, func(uid string) bool { return slices.Contains(uids, uid) })
			return err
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
