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
		t.Setenv("KITTY_SSH_ASKPASS_PID", x.kitten_pid)
		if actual := is_ssh_for_destination(x.ssh_pid, lookup); actual != x.expected {
			t.Fatalf("ssh_pid: %d kitten_pid: %#v: %v != %v", x.ssh_pid, x.kitten_pid, actual, x.expected)
		}
	}
	for name, f := range map[string]func(int) (int, error){"default": parent_pid, "ps": parent_pid_from_ps} {
		if ppid, err := f(os.Getpid()); err != nil || ppid != os.Getppid() {
			t.Fatalf("Incorrect parent pid from %s: %d != %d with error: %v", name, ppid, os.Getppid(), err)
		}
	}
	// The environment set by the kitten is what askpass uses
	for _, x := range []string{"HOST", "USER", "PID", "OVERRIDES"} {
		t.Setenv("KITTY_SSH_ASKPASS_"+x, "") // restored when the test ends
	}
	set_askpass_lookup_env("host", "user", nil)
	parents[20] = os.Getpid()
	if !is_ssh_for_destination(20, lookup) || is_ssh_for_destination(30, lookup) {
		t.Fatal("The environment set for askpass does not identify the ssh started by this process")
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
		{"Password for u@HOTPOT.COM: ", password, secret, password},
		{"Password for hotpot: ", password, secret, password},
		{"Enter alice@hotpot's old password: ", password, secret, password},
		// OpenSSH < 8.5 does not add (user@host)
		{"(OTP) Password: ", password, secret, code},
		{"(2FA) Enter value: ", password, secret, code},
		{"TOTP password: ", password, secret, code},
		{"Enter TOTP: ", password, secret, code},
		{"YubiOTP: ", password, secret, code},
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
		actual, ok, err := autofill_response(x.msg, cfg, now)
		if actual != x.expected || ok != (x.expected != "") || (err != nil) != (x.secret == "not base32!") {
			t.Fatalf("%#v: %#v (%v) != %#v with error: %v", x, actual, ok, x.expected, err)
		}
	}
}

func TestAskpassAutofillRejectsInvalidTOTPSettings(t *testing.T) {
	const secret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	for _, x := range []struct{ period, digits int64 }{
		{0, 6}, {-1, 6}, {30, -1}, {30, 0}, {30, 10}, {30, 32},
	} {
		cfg := NewConfig()
		cfg.Totp_secret = secret
		cfg.Totp_period, cfg.Totp_digits = x.period, x.digits
		actual, ok, err := autofill_response("(alice@host) One-time password: ", cfg, time.Unix(59, 0))
		if actual != "" || ok || err == nil {
			t.Errorf("%#v: unexpected autofill response %#v (%v) with error: %v", x, actual, ok, err)
		}
	}
}
