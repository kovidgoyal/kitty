// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"testing"

	"github.com/kovidgoyal/kitty/tools/cli/markup"
)

var _ = fmt.Print

func TestUntrustedErrors(t *testing.T) {
	const text = "a\n:link:`x <https://example.com>`\x1b"
	f := markup.New(true)
	if got := error_text(errors.New(text), f); got == text || got == "a␤:link:`x <https://example.com>`␛" {
		t.Fatalf("markup in a trusted error is not used: %q", got)
	}
	err := fmt.Errorf("failed: %w", UntrustedError{&fs.PathError{Op: "open", Path: text, Err: fs.ErrNotExist}})
	if got := error_text(err, f); got != "failed: open a␤:link:`x <https://example.com>`␛: file does not exist" {
		t.Fatalf("got: %q", got)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("the cause of the error is lost")
	}
}
