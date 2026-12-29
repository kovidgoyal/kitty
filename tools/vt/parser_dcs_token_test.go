// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"testing"
)

// That of the private commands in the tests
const test_token = "tk"

// A parser that accepts the private commands with test_token
func new_test_parser(h Handler) *Parser {
	p := NewParser(h)
	p.ImageCommandToken = test_token
	return p
}

// Private commands without the token of the parser are ignored
func TestPrivateImageCommandsNeedToken(t *testing.T) {
	for _, token := range []string{"", "tk"} {
		for _, command := range []string{"b0000000000000000|", "|b0000000000000000|", "x|b0000000000000000|", "tkk|b0000000000000000|", "t|b0000000000000000|"} {
			c := &graphics_counter{}
			p := NewParser(c)
			p.ImageCommandToken = token
			handled := 0
			p.h = &private_command_counter{graphics_counter: c, count: &handled}
			p.Parse([]byte("\x1bP@kitty-image|" + command + "s=1,v=1,i=1,f=24\x1b\\"))
			if handled != 0 {
				t.Fatalf("The command %q was accepted by a parser with the token %q", command, token)
			}
		}
	}
}

type private_command_counter struct {
	*graphics_counter
	count *int
}

func (c *private_command_counter) HandleGraphicsCommand(*GraphicsCommand, []byte) { *c.count++ }
