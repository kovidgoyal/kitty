// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package domain

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var _ = fmt.Print

func TestDomainConnectRequestFiles(t *testing.T) {
	dir := t.TempDir()
	names := func() (ans []string) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			ans = append(ans, e.Name())
		}
		return
	}
	token := strings.Repeat("a1", 16)
	for _, bad := range []string{"", "x", "../" + token, token + "/x", token + "\n", strings.ToUpper(token), token + "0"} {
		if _, err := create_connect_request(dir, bad, nil); err == nil {
			t.Fatalf("The token %#v was accepted", bad)
		}
	}
	if n := names(); len(n) > 0 {
		t.Fatalf("Unexpected files: %v", n)
	}
	path, err := create_connect_request(dir, token, []byte("data"))
	if err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o600 || st.Size() != 4 {
		t.Fatalf("Unexpected request: %v %v", st, err)
	}
	// that of another process is neither used nor removed
	if _, err = create_connect_request(dir, token, []byte("other")); err == nil {
		t.Fatal("An existing request was overwritten")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "data" {
		t.Fatalf("The existing request was changed: %#v %v", string(data), err)
	}

	now := time.Now()
	old := now.Add(-2 * connect_request_max_age)
	abandoned := connect_request_prefix + strings.Repeat("0", 32)
	keep := []string{connect_request_prefix + "x", "kitty.conf"}
	for _, name := range append([]string{abandoned}, keep...) {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	remove_abandoned_connect_requests(dir, now)
	expected := append([]string{filepath.Base(path)}, keep...)
	slices.Sort(expected)
	if n := names(); !slices.Equal(n, expected) {
		t.Fatalf("Unexpected files: %v != %v", n, expected)
	}
}
