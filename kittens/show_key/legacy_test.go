// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package show_key

import (
	"testing"
)

func TestFormatKey(t *testing.T) {
	for _, x := range []struct{ key, unix, send_text string }{
		{"a", "a", "a"},
		{"\x03", "^C", `\x03`},
		{"\x7f", "^?", `\x7f`},
		{"\x1b[A", "^[[A", `\x1b[A`},
		{"é", "é", "é"},
		{"я", "я", "я"},
		{"€", "€", "€"},
		{"\x1bé", "^[é", `\x1bé`},
	} {
		unix, send_text := format_key([]byte(x.key))
		if unix != x.unix || send_text != x.send_text {
			t.Errorf("format_key(%q) = %q, %q want %q, %q", x.key, unix, send_text, x.unix, x.send_text)
		}
	}
}
