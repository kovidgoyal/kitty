// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package utils

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"testing"
)

var _ = fmt.Print

// The order must be the same as in get_config_dir() in kitty/launcher/utils.h
func TestConfigDirOrder(t *testing.T) {
	base := t.TempDir()
	dir := func(name string) string { return filepath.Join(base, name) }
	t.Setenv("HOME", base)
	t.Setenv("KITTY_CONFIG_DIRECTORY", "")
	t.Setenv("XDG_CONFIG_HOME", dir("xdg"))
	t.Setenv("XDG_CONFIG_DIRS", ":"+dir("d1")+":"+dir("d2"))
	check := func(expected string) {
		t.Helper()
		if actual := ConfigDirForName("kitty.conf"); actual != filepath.Join(expected, "kitty") {
			t.Fatalf("Unexpected config dir: %s instead of the one in %s", actual, expected)
		}
	}
	check(dir("xdg")) // none exist
	for _, name := range []string{"d2", "d1", ".config", "xdg"} {
		q := filepath.Join(dir(name), "kitty")
		if err := os.MkdirAll(q, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(q, "kitty.conf"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		check(dir(name))
	}
}

func TestExpanduserWithoutHome(t *testing.T) {
	usr, err := user.Current()
	if err != nil || usr.HomeDir == "" {
		t.Skip("the current user has no home directory")
	}
	t.Setenv("HOME", "")
	for path, expected := range map[string]string{"~": usr.HomeDir, "~/x": usr.HomeDir + Sep + "x", "x/~": "x/~"} {
		if actual := Expanduser(path); actual != expected {
			t.Fatalf("Expanduser(%#v) returned %#v instead of %#v", path, actual, expected)
		}
	}
}
