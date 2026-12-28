// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kovidgoyal/kitty/tools/cli/markup"
)

var _ = fmt.Print

func TestDomainList(t *testing.T) {
	d := run_daemon(t)
	conf := t.TempDir()
	t.Setenv("KITTY_PID", "")
	t.Setenv("KITTY_CONFIG_DIRECTORY", conf)
	if err := os.WriteFile(filepath.Join(conf, "domains.conf"), fmt.Appendf(nil, "alias mine %s\nalias all %s\nalias bad tcp://x\nalias\ndomain all\nallow_remote_control yes\n", d.address, d.address), 0o600); err != nil {
		t.Fatal(err)
	}
	find := func() *DomainInfo {
		t.Helper()
		// tests running in parallel can have domains as well
		domains, _ := running_domains(true)
		if i := slices.IndexFunc(domains, func(x DomainInfo) bool { return x.Address == d.address.String() }); i > -1 {
			return &domains[i]
		}
		return nil
	}
	c := d.connect()
	a, conn := c.run(`printf '\033]2;the title\a'; echo ready; exec sleep 100`)
	read_until(t, conn, "ready")
	b, _ := c.run("exec sleep 100")
	info := find()
	if info == nil || info.Pid != os.Getpid() || len(info.Groups) != 1 || info.Groups[0].Windows[0].Title != "the title" {
		t.Fatalf("Unexpected listing: %#v", info)
	}
	if err := c.Request("set-layout", SetLayoutArgs{Group: "s", Layout: Layout{Id: "1", Uids: []string{a}, Layout: "x"}}, nil); err != nil {
		t.Fatal(err)
	}
	if l := find().Groups[0].Layouts; len(l) != 1 || l[0].Layout != "x" {
		t.Fatalf("Unexpected layouts: %#v", l)
	}
	if di, err := domain_info(d.address, false); err != nil || di.Groups[0].Layouts != nil {
		t.Fatalf("Unexpected listing without layouts: %#v with error: %v", di, err)
	}
	var out bytes.Buffer
	format_domains(&out, []DomainInfo{*info}, markup.New(false))
	for _, q := range []string{d.address.String() + " (all, mine)  all windows can use remote control\n", short_uid(a) + "  the title\n", short_uid(b) + "  sh -c exec sleep 100\n", "Group: s"} {
		if !strings.Contains(out.String(), q) {
			t.Errorf("%#v not in:\n%s", q, out.String())
		}
	}

	if err := kill_windows(d.address, []string{"nope"}); err == nil {
		t.Error("Killing an unknown window did not fail")
	}
	if err := kill_windows(d.address, []string{strings.ToLower(a[:12])}); err != nil {
		t.Fatal(err)
	}
	if s := c.list(); len(s) != 1 || len(s[0].Windows) != 1 || s[0].Windows[0].Uid != b {
		t.Fatalf("Unexpected windows: %v", s)
	}
	if err := kill_windows(d.address, nil); err != nil {
		t.Fatal(err)
	}
	if s := c.list(); len(s) != 0 {
		t.Fatalf("Unexpected windows: %v", s)
	}

	if q, err := resolve_address("mine"); err != nil || q != d.address {
		t.Errorf("The name of a domain was resolved to %v with error: %v", q, err)
	}
	if q, err := resolve_address("bad"); err == nil {
		t.Errorf("An unusable domain was resolved to %v", q)
	}
	_ = c.Close()
	d.expect_exit()
	if info = find(); info != nil {
		t.Fatalf("A domain that is not running is listed: %#v", info)
	}
	if path, err := d.address.registration_path(); err != nil {
		t.Error(err)
	} else if _, err = os.Stat(path); err == nil {
		t.Error("The registration of the domain was not removed")
	}
	if err := kill_windows(d.address, nil); err == nil {
		t.Error("Killing a domain that is not running did not fail")
	}
}

// TestDomainsConf checks that domains.conf is read as kitty reads it, see test_domains_conf
func TestDomainsConf(t *testing.T) {
	data, err := os.ReadFile("../../../kitty_tests/domains_conf.json")
	if err != nil {
		t.Fatal(err)
	}
	var tc struct {
		Conf     []string          `json:"conf"`
		Aliases  map[string]string `json:"aliases"`
		BadLines []int             `json:"bad_lines"`
		Allowed  map[string]bool   `json:"allowed"`
	}
	if err = json.Unmarshal(data, &tc); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "domains.conf")
	if err = os.WriteFile(path, []byte(strings.Join(tc.Conf, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := load_domains_config(path)
	if err != nil {
		t.Fatal(err)
	}
	aliases := make(map[string]string, len(c.aliases))
	for name, a := range c.aliases {
		aliases[name] = a.String()
	}
	if !maps.Equal(aliases, tc.Aliases) {
		t.Errorf("Unexpected aliases: %v", aliases)
	}
	// invalid aliases are only reported by kitty
	var bad_lines, expected []int
	for _, x := range c.conf.BadLines {
		bad_lines = append(bad_lines, x.Line_number)
	}
	for _, n := range tc.BadLines {
		if !strings.HasPrefix(tc.Conf[n-1], "alias") {
			expected = append(expected, n)
		}
	}
	if !slices.Equal(bad_lines, expected) {
		t.Errorf("Unexpected bad lines: %v", bad_lines)
	}
	for spec, allowed := range tc.Allowed {
		if a, err := ParseAddress(spec); err != nil {
			t.Error(err)
		} else if c.allows_remote_control(a) != allowed {
			t.Errorf("Remote control for %s is not: %v", spec, allowed)
		}
	}
}

func TestDomainRemembered(t *testing.T) {
	t.Setenv("KITTY_PID", "")
	t.Setenv("KITTY_CONFIG_DIRECTORY", t.TempDir())
	dir, err := sockets_dir()
	if err != nil {
		t.Fatal(err)
	}
	address, err := ParseAddress(fmt.Sprintf("ssh://me@remembered.test/%d -o A=b", os.Getpid()))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, address.hash()+"-test"+remembered_suffix)
	t.Cleanup(func() { _ = os.Remove(path) })
	if err = os.WriteFile(path, fmt.Appendf(nil, `{"address": %#v}`, address.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	find := func() (ans []DomainInfo) {
		domains, _ := running_domains(false)
		return slices.DeleteFunc(domains, func(x DomainInfo) bool { return x.Address != address.String() })
	}
	// it is listed without connecting to it
	found := find()
	if len(found) != 1 || !found[0].IsRemembered || len(found[0].Groups) != 0 {
		t.Fatalf("Unexpected listing: %#v", found)
	}
	var out bytes.Buffer
	format_domains(&out, found, markup.New(false))
	if q := "kitten domain ls '" + address.String() + "'"; !strings.Contains(out.String(), q) {
		t.Errorf("%#v not in:\n%s", q, out.String())
	}
	if err = forget_domain(address); err != nil {
		t.Fatal(err)
	}
	if found = find(); len(found) != 0 {
		t.Fatalf("Unexpected listing: %#v", found)
	}
	if err = forget_domain(address); err == nil {
		t.Error("Forgetting a domain that is not remembered did not fail")
	}
}

// TestDomainRememberedContainer checks that domains in containers that are no longer running are forgotten
func TestDomainRememberedContainer(t *testing.T) {
	t.Setenv("KITTY_CONFIG_DIRECTORY", t.TempDir())
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	dir, err := sockets_dir()
	if err != nil {
		t.Fatal(err)
	}
	address, err := ParseAddress(fmt.Sprintf("podman://kitty-test-%d", os.Getpid()))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, address.hash()+"-test"+remembered_suffix)
	t.Cleanup(func() { _ = os.Remove(path) })
	if err = os.WriteFile(path, fmt.Appendf(nil, `{"address": %#v}`, address.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		script   string
		is_found bool
	}{
		{"echo running", true}, {"echo cannot connect >&2; exit 1", true}, {"echo paused", true},
		{"echo exited", false},
	} {
		if err = os.WriteFile(filepath.Join(bin, "podman"), []byte("#!/bin/sh\n"+tc.script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		domains, errs := running_domains(false)
		if found := slices.ContainsFunc(domains, func(x DomainInfo) bool { return x.Address == address.String() }); found != tc.is_found {
			t.Errorf("Remembered: %v with podman doing: %s errors: %v", found, tc.script, errs)
		}
	}
	if _, err = os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("The domain in a stopped container was not forgotten: %v", err)
	}
}

// TestDomainRemoteControlGrants checks the windows that kitty recorded as being allowed to use remote control
func TestDomainRemoteControlGrants(t *testing.T) {
	d := run_daemon(t)
	c := d.connect()
	a, _ := c.run("exec sleep 100")
	b, _ := c.run("exec sleep 100")
	dir, err := sockets_dir()
	if err != nil {
		t.Fatal(err)
	}
	grant := func(address, uid string) string {
		t.Helper()
		data, err := json.Marshal(map[string]string{"address": address, "uid": uid})
		if err != nil {
			t.Fatal(err)
		}
		f, err := os.CreateTemp(dir, "test-*"+remote_control_grant_suffix)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Remove(f.Name()) })
		if _, err = f.Write(data); err == nil {
			err = f.Close()
		}
		if err != nil {
			t.Fatal(err)
		}
		return f.Name()
	}
	exists := func(path string) bool {
		_, err := os.Stat(path)
		return err == nil
	}
	first, second, other := grant(d.address.String(), a), grant(d.address.String(), b), grant(d.address.String()+"-other", a)
	allowed := func() (ans []string) {
		t.Helper()
		info, err := domain_info(d.address, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range info.Groups[0].Windows {
			if w.AllowsRemoteControl {
				ans = append(ans, w.Uid)
			}
		}
		var out bytes.Buffer
		format_domains(&out, []DomainInfo{info}, markup.New(false))
		if n := strings.Count(out.String(), "can use remote control"); n != len(ans) {
			t.Errorf("%d windows are shown as able to use remote control instead of %d", n, len(ans))
		}
		return
	}
	var evil bytes.Buffer
	format_domains(&evil, []DomainInfo{{Address: "ssh://x", Groups: []GroupInfo{{Name: "g\x1b]2;x\a", Windows: []WindowInfo{{Uid: "\x1b[31mu"}}}}}}, markup.New(false))
	if strings.ContainsAny(evil.String(), "\x1b\a") {
		t.Errorf("Escape codes were not removed: %#v", evil.String())
	}
	if q := allowed(); !slices.Equal(q, []string{a, b}) {
		t.Fatalf("Unexpected windows: %v", q)
	}
	if err := kill_windows(d.address, []string{a}); err != nil {
		t.Fatal(err)
	}
	if exists(first) || !exists(second) {
		t.Fatal("Only the record of the window that was killed must be removed")
	}
	if err := forget_domain(d.address); err != nil {
		t.Fatal(err)
	}
	if exists(second) || !exists(other) || len(allowed()) != 0 {
		t.Fatal("Only the records of the domain that was forgotten must be removed")
	}
}

// TestDomainUnusedRemoteControlGrants checks that listing domains removes what crashes leave behind
func TestDomainUnusedRemoteControlGrants(t *testing.T) {
	t.Setenv("KITTY_CONFIG_DIRECTORY", t.TempDir())
	d := run_daemon(t)
	c := d.connect()
	uid, _ := c.run("exec sleep 100")
	dir, err := sockets_dir()
	if err != nil {
		t.Fatal(err)
	}
	// not t.TempDir(), its path can be too long for a socket
	tdir, err := os.MkdirTemp("", "kd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tdir) })
	crashed := filepath.Join(tdir, "s")
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: crashed, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	l.SetUnlinkOnClose(false)
	if err = l.Close(); err != nil {
		t.Fatal(err)
	}
	grant := func(address string) string { return fmt.Sprintf(`{"address": %#v, "uid": %#v}`, address, uid) }
	for _, tc := range []struct {
		name, data   string
		is_old, kept bool
	}{
		{"remembered" + remembered_suffix, `{"address": "ssh://remembered"}`, true, true},
		{"running" + remote_control_grant_suffix, grant(d.address.String()), true, true},
		{"crashed" + remote_control_grant_suffix, grant("unix:" + crashed), false, false},
		{"stopped" + remote_control_grant_suffix, grant("local:not-running"), false, false},
		{"ssh" + remote_control_grant_suffix, grant("ssh://remembered"), true, true},
		{"gone" + remote_control_grant_suffix, grant("ssh://forgotten"), false, false},
		{"empty" + remote_control_grant_suffix, "", false, true},
		{"old-empty" + remote_control_grant_suffix, "", true, false},
		{"old-bad" + remote_control_grant_suffix, grant("nope:x"), true, false},
		{"tmpnew.tmp", "", false, true},
		{"tmpold.tmp", "", true, false},
		{"other", "", true, true},
	} {
		path := filepath.Join(dir, tc.name)
		t.Cleanup(func() { _ = os.Remove(path) })
		if err := os.WriteFile(path, []byte(tc.data), 0o600); err != nil {
			t.Fatal(err)
		}
		if tc.is_old {
			when := time.Now().Add(-2 * min_age_of_abandoned_files)
			if err := os.Chtimes(path, when, when); err != nil {
				t.Fatal(err)
			}
		}
		defer func() {
			if _, err := os.Stat(path); (err == nil) != tc.kept {
				t.Errorf("Unexpected result for %s, wanted kept: %v got: %v", tc.name, tc.kept, err)
			}
		}()
	}
	if _, errs := running_domains(false); len(errs) > 0 {
		t.Error(errs)
	}
}
