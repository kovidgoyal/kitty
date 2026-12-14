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
	if res[0].not_bol != res[0].Regexp {
		t.Fatal("an expression without ^ is compiled twice")
	}
	// After the start of the text ^ never matches, as with REG_NOTBOL in C, the rest is unchanged, with leftmost
	// longest matching
	res, errs = CompileDetectURLRegex("^ab|c+", "(^[[:alpha:]]+|x)y{2,3}")
	if len(res) != 2 || len(errs) != 0 {
		t.Fatalf("unexpected result: %v %v", res, errs)
	}
	for _, c := range []struct {
		re                      DetectURLRegex
		text, at_start, not_bol string
	}{
		{res[0], "abccc", "ab", "ccc"},
		{res[0], "ccab", "cc", "cc"},
		{res[1], "abyyy", "abyyy", ""},
		{res[1], "xyyyy", "xyyyy", "xyyy"},
	} {
		if m := c.re.FindString(c.text); m != c.at_start {
			t.Errorf("%s at the start of %q: %q", c.re, c.text, m)
		}
		if m := c.re.not_bol.FindString(c.text); m != c.not_bol {
			t.Errorf("%s after the start of %q: %q", c.re, c.text, m)
		}
	}
}
