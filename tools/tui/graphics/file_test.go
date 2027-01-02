// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package graphics_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/kovidgoyal/kitty/tools/tui/graphics"
	"github.com/kovidgoyal/kitty/tools/utils"
	"github.com/kovidgoyal/kitty/tools/vt"
)

func TestVerifiedSharedMemoryTransmission(t *testing.T) {
	for _, verified := range []bool{true, false} {
		gc := graphics.GraphicsCommand{}
		m, data, payload, err := gc.CreateSharedMemory("kitty-test-*", 3, verified)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = m.Unlink() }()
		copy(data, "abc")
		if err = m.Close(); err != nil {
			t.Fatal(err)
		}
		expected := utils.IfElse(verified, graphics.GRT_transmission_verified_sharedmem, graphics.GRT_transmission_sharedmem)
		if gc.Transmission() != expected {
			t.Fatalf("Unexpected transmission medium: %s", gc.Transmission())
		}
		var policy vt.ImageFilePolicy
		name := utils.IfElse(verified, byte('S'), byte('s'))
		if actual, _, _, _ := policy.ReadImageData(name, string(payload), 0, uint32(gc.DataSize()), 100); string(actual) != "abc" {
			t.Fatalf("The payload was not accepted: %s", payload)
		}
	}
}

func TestTemporaryFileTransmission(t *testing.T) {
	for _, verified := range []bool{true, false} {
		f, err := os.CreateTemp("", "tty-graphics-protocol-*")
		if err != nil {
			t.Fatal(err)
		}
		defer os.Remove(f.Name())
		gc := graphics.GraphicsCommand{}
		payload, err := gc.WriteTemporaryFile(f, []byte("abc"), verified)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		expected := utils.IfElse(verified, graphics.GRT_transmission_verified_tempfile, graphics.GRT_transmission_tempfile)
		if gc.Transmission() != expected {
			t.Fatalf("Unexpected transmission medium: %s", gc.Transmission())
		}
		var policy vt.ImageFilePolicy
		name := utils.IfElse(verified, byte('T'), byte('t'))
		if actual, _, _, _ := policy.ReadImageData(name, string(payload), 0, uint32(gc.DataSize()), 100); string(actual) != "abc" {
			t.Fatalf("The payload was not accepted: %s", payload)
		}
	}
}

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
	if data, _, _, _ := policy.ReadImageData('F', string(payload), 0, 0, 100); string(data) != "abc" {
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
