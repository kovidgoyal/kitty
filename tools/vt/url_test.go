// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"testing"
)

// Invalid expressions are left out, as in C, which logs them, see test_detect_url_regex in kitty_tests/screen.py
func TestCompileDetectURLRegex(t *testing.T) {
	res, errs := CompileDetectURLRegex("(", "fo+", "[[:alnum:]]+:[0-9]+")
	if len(res) != 2 || len(errs) != 1 || res[0].String() != "fo+" {
		t.Fatalf("unexpected result: %v %v", res, errs)
	}
	// leftmost longest, as POSIX regcomp() matches
	if m := res[0].FindString("xfoooo"); m != "foooo" {
		t.Fatalf("unexpected match: %q", m)
	}
}
