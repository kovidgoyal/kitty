// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package utils

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

func TestIsLocalHost(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "kitty_tests", "local_host_tests.json"))
	if err != nil {
		t.Fatal(err)
	}
	var groups []struct {
		Local_hostname string      `json:"local_hostname"`
		Tests          [][2]string `json:"tests"`
	}
	if err = json.Unmarshal(raw, &groups); err != nil {
		t.Fatal(err)
	}
	if len(groups) == 0 {
		t.Fatal("no tests")
	}
	for _, g := range groups {
		for _, x := range g.Tests {
			u, err := url.Parse(x[0])
			if err != nil {
				t.Fatal(err)
			}
			if actual, expected := IsLocalHost(u.Hostname(), g.Local_hostname), x[1] != "other"; actual != expected {
				t.Errorf("%q on %q: want %v got %v", x[0], g.Local_hostname, expected, actual)
			}
		}
	}
}
