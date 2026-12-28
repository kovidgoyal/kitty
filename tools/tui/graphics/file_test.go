// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package graphics_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/kovidgoyal/kitty/tools/tui/graphics"
	"github.com/kovidgoyal/kitty/tools/vt"
)

func TestVerifiedFileTransmission(t *testing.T) {
	path := filepath.Join(t.TempDir(), "image:with colon")
	if err := os.WriteFile(path, []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	gc := graphics.GraphicsCommand{}
	payload := gc.SetFile(path, true)
	if gc.Transmission() != graphics.GRT_transmission_verified_file {
		t.Fatalf("Unexpected transmission medium: %s", gc.Transmission())
	}
	// the terminal must accept the metadata
	var policy vt.ImageFilePolicy
	if data, _, _ := policy.ReadImageData('F', string(payload), 0, 0, 100); string(data) != "abc" {
		t.Fatalf("The payload was not accepted: %s", payload)
	}
	for _, x := range []struct {
		path     string
		verified bool
	}{{path, false}, {path + "-missing", true}} {
		if payload := gc.SetFile(x.path, x.verified); string(payload) != x.path || gc.Transmission() != graphics.GRT_transmission_file {
			t.Fatalf("Unexpected payload for %+v: %s %s", x, gc.Transmission(), payload)
		}
	}
}
