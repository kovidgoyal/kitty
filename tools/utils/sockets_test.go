// License: GPLv3 Copyright: 2022, Kovid Goyal, <kovid at kovidgoyal.net>

package utils

import (
	"fmt"
	"runtime"
	"testing"
)

func TestParseSocketAddress(t *testing.T) {
	en := "unix"
	ea := "/tmp/test"
	var eerr error = nil

	test := func(spec string) {
		n, a, err := ParseSocketAddress(spec)
		if err != eerr {
			if eerr == nil {
				t.Fatalf("Parsing of %s failed with unexpected error: %s", spec, err)
			}
			if err == nil {
				t.Fatalf("Parsing of %s did not fail, unexpectedly", spec)
			}
			return
		}
		if a != ea {
			t.Fatalf("actual != expected, %s != %s, when parsing %s", a, ea, spec)
		}
		if n != en {
			t.Fatalf("actual != expected, %s != %s, when parsing %s", n, en, spec)
		}
	}

	testf := func(spec string, netw string, addr string) {
		eerr = nil
		en = netw
		ea = addr
		test(spec)
	}
	teste := func(spec string, e string) {
		eerr = fmt.Errorf("%s", e)
		test(spec)
	}

	test("unix:/tmp/test")
	if runtime.GOOS == "linux" {
		ea = "@test"
	} else {
		eerr = fmt.Errorf("bad kitty")
	}
	test("unix:@test")
	testf("tcp:localhost:123", "tcp", "localhost:123")
	testf("tcp:1.1.1.1:123", "tcp", "1.1.1.1:123")
	testf("tcp4:1.1.1.1:123", "tcp4", "1.1.1.1:123")
	testf("tcp6:localhost:123", "tcp6", "localhost:123")
	testf("tcp:[::1]:123", "tcp", "[::1]:123")
	testf("tcp6:[::1]:123", "tcp6", "[::1]:123")
	// unbracketed IPv6 addresses as accepted by kitty --listen-on
	testf("tcp6:::1:123", "tcp6", "[::1]:123")
	testf("tcp6:fe80::1%eth0:123", "tcp6", "[fe80::1%eth0]:123")
	testf("tcp6:[fe80::1%eth0]:123", "tcp6", "[fe80::1%eth0]:123")
	testf("tcp:localhost:0", "tcp", "localhost:0")
	teste("tcp:localhost", "bad kitty")
	teste("tcp:1.1.1.1", "bad kitty")
	teste("tcp:fe80::1", "bad kitty")
	teste("tcp:localhost:http", "bad kitty")
	teste("tcp:localhost:65536", "bad kitty")
	teste("tcp:a:b:123", "bad kitty")
	// ip networks are TCP connections to IP addresses
	testf("ip:1.1.1.1:123", "tcp", "1.1.1.1:123")
	testf("ip4:1.1.1.1:123", "tcp4", "1.1.1.1:123")
	testf("ip6:[::1]:123", "tcp6", "[::1]:123")
	testf("ip6:::1:123", "tcp6", "[::1]:123")
	teste("ip:localhost:123", "bad kitty")
	teste("ip4:localhost:123", "bad kitty")
	teste("ip:1.1.1.1", "bad kitty")
	testf("fd:3", "fd", "3")
	teste("fd:-1", "bad kitty")
	teste("xxx", "bad kitty")
	teste("xxx:yyy", "bad kitty")
	teste(":yyy", "bad kitty")
}
