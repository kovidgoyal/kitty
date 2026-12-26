// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kovidgoyal/kitty/tools/cli/markup"
)

var _ = fmt.Print

func TestDomainList(t *testing.T) {
	d := run_daemon(t)
	conf := t.TempDir()
	t.Setenv("KITTY_PID", "")
	t.Setenv("KITTY_CONFIG_DIRECTORY", conf)
	if err := os.WriteFile(filepath.Join(conf, "kitty.conf"), fmt.Appendf(nil, "domain mine %s\ndomain bad tcp://x\ndomain\n", d.address), 0o600); err != nil {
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
	for _, q := range []string{d.address.String(), short_uid(a) + "  the title\n", short_uid(b) + "  sh -c exec sleep 100\n", "Group: s"} {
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
