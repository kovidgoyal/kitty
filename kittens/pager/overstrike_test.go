// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"testing"
)

var _ = fmt.Print

func TestOverstrikeDecoding(t *testing.T) {
	const B, b, U, u = "\x1b[1m", "\x1b[22m", "\x1b[4m", "\x1b[24m"
	for input, expected := range map[string]string{
		"plain text\n":             "plain text\n",
		"no newline":               "no newline",
		"N\bNA\bAM\bME\bE\n":       B + "NAME" + b + "\n",
		"_\bf_\bi_\bl_\be x":       U + "file" + u + " x",
		"x\b_y":                    U + "x" + u + "y",
		"_\bX\bX.":                 B + U + "X" + b + u + ".",
		"+\bo item":                "• item",
		"o\b+":                     "•",
		"a\bb":                     "b",
		"_\b_":                     B + "_" + b,
		"é\béü":                    B + "é" + b + "ü",
		"字\b\b字 字\b字":              B + "字" + b + " " + B + "字" + b,
		"x\b\n":                    "x\b\n",
		"\b\bx":                    "\b\bx",
		"a\x1b[31mb\bb\x1b[m\n":    "a\x1b[31m" + B + "b" + b + "\x1b[m\n",
		"B\bBo\bol\bld\bd \bc_\bu": B + "Bold" + b + "c" + U + "u" + u,
	} {
		decode := func(pieces ...string) string {
			d := new_overstrike_decoder()
			ans := ""
			for i, p := range pieces {
				ans += string(d.decode([]byte(p), i == len(pieces)-1))
			}
			return ans
		}
		if actual := decode(input); actual != expected {
			t.Fatalf("decoding %q gave %q not %q", input, actual, expected)
		}
		// the same whatever the pieces the input is read in
		for i := 1; i < len(input); i++ {
			if actual := decode(input[:i], input[i:], ""); actual != expected {
				t.Fatalf("decoding %q split at %d gave %q not %q", input, i, actual, expected)
			}
		}
		bytes := make([]string, 0, len(input)+1)
		for i := range len(input) {
			bytes = append(bytes, input[i:i+1])
		}
		if actual := decode(append(bytes, "")...); actual != expected {
			t.Fatalf("decoding %q a byte at a time gave %q not %q", input, actual, expected)
		}
	}
}
