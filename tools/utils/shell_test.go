// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package utils

import (
	"fmt"
	"testing"
)

var _ = fmt.Print

func TestEscapeSHMetaCharacters(t *testing.T) {
	for x, expected := range map[string]string{
		"a b(1).png":     `a\ b\(1\).png`,
		"a*b?.png":       `a\*b\?.png`,
		"[draft].png":    `\[draft\].png`,
		"{x,y}.png":      `\{x,y\}.png`,
		"c`id`.png":      "c\\`id\\`.png",
		"#a!b^c.png":     `\#a\!b\^c.png`,
		"=a=b.png":       `\=a=b.png`,
		"~/a~b.png":      `~/a\~b.png`,
		"a\nb.png":       `a$'\n'b.png`,
		"a\\b$c'd\".png": `a\\b\$c\'d\".png`,
	} {
		if actual := EscapeSHMetaCharacters(x); actual != expected {
			t.Fatalf("Escaping %#v gave %#v instead of %#v", x, actual, expected)
		}
	}
}
