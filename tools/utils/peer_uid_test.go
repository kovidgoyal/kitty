// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package utils

import (
	"fmt"
	"net"
	"os"
	"runtime"
	"testing"
)

var _ = fmt.Print

func TestAbstractSocketServer(t *testing.T) {
	for _, x := range []struct {
		server, ours int
		want         bool
	}{{1000, 1000, true}, {0, 1000, true}, {1000, 0, true}, {1001, 1000, false}} {
		if got := is_server_trusted(x.server, x.ours); got != x.want {
			t.Errorf("Unexpected result for %+v: %v", x, got)
		}
	}
	if runtime.GOOS != "linux" {
		return
	}
	address := fmt.Sprintf("@kitty-test-peer-uid-%d", os.Getpid())
	l, err := net.Listen("unix", address)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	c, err := net.Dial("unix", address)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if err = CheckAbstractSocketServer(c, address); err != nil {
		t.Fatal(err)
	}
}
