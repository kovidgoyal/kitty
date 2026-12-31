// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package ssh

import (
	"errors"
	"fmt"
	"os"
	"testing"
	"time"
)

var _ = fmt.Print

func TestAskpassOnlyForDestination(t *testing.T) {
	// kitten (10) -> ssh to destination (20) -> ssh to jump host (30) -> ssh to another jump host (40)
	// and a jump host ssh run via a shell (51) by ProxyCommand
	parents := map[int]int{20: 10, 30: 20, 40: 30, 50: 20, 51: 50}
	lookup := func(pid int) (int, error) {
		if ans, found := parents[pid]; found {
			return ans, nil
		}
		return 0, errors.New("no such process")
	}
	for _, x := range []struct {
		ssh_pid    int
		kitten_pid string
		expected   bool
	}{
		{20, "10", true},
		{30, "10", false}, {40, "10", false}, {51, "10", false},
		{99, "10", false}, // lookup fails
		{20, "", false}, {20, "x", false}, {99, "0", false}, {20, "-1", false},
	} {
		if actual := is_ssh_for_destination(x.ssh_pid, x.kitten_pid, lookup); actual != x.expected {
			t.Fatalf("ssh_pid: %d kitten_pid: %#v: %v != %v", x.ssh_pid, x.kitten_pid, actual, x.expected)
		}
	}
	// The real lookup
	if ppid, err := parent_pid(os.Getpid()); err != nil || ppid != os.Getppid() {
		t.Fatalf("Incorrect parent pid: %d != %d with error: %v", ppid, os.Getppid(), err)
	}
}

func TestAskpassAutofill(t *testing.T) {
	const password, secret = "pw", "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	now := time.Unix(59, 0)
	const code = "287082" // from RFC 6238
	for _, x := range []struct{ msg, password, secret, expected string }{
		{"alice@host's password: ", password, secret, password},
		{"(alice@host) Password: ", password, secret, password},
		{"(alice@host) Verification code: ", password, secret, code},
		{"(alice@host) One-time password: ", password, secret, code},
		{"(alice@host) One-time password (OTP): ", "", secret, code},
		// words in the user and host names are not part of the question
		{"alice@hotpot's password: ", password, secret, password},
		{"(alice@hotpot) Password: ", password, secret, password},
		{"(password@host) Token: ", password, secret, ""},
		// only one of the secrets is present
		{"(alice@host) One-time password: ", password, "", password},
		{"(alice@host) Verification code: ", password, "", ""},
		{"alice@host's password: ", "", secret, ""},
		// the password must not be used when the code cannot be generated
		{"(alice@host) One-time password: ", password, "not base32!", ""},
		{"Enter passphrase for key '/home/password/otp': ", password, secret, ""},
	} {
		cfg := NewConfig()
		cfg.Password, cfg.Totp_secret = x.password, x.secret
		actual, ok := autofill_response(x.msg, cfg, now)
		if actual != x.expected || ok != (x.expected != "") {
			t.Fatalf("%#v: %#v (%v) != %#v", x, actual, ok, x.expected)
		}
	}
}
