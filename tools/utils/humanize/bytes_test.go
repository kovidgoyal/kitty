// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package humanize

import (
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestBytes(t *testing.T) {
	q := func(s uint64, si, iec string) {
		if diff := cmp.Diff(si, Bytes(s)); diff != "" {
			t.Fatalf("Failed for %d: %s", s, diff)
		}
		if diff := cmp.Diff(iec, IBytes(s)); diff != "" {
			t.Fatalf("Failed for %d (IEC): %s", s, diff)
		}
	}
	q(9, "9 B", "9 B")
	q(1000, "1.0 kB", "1000 B")
	q(1024, "1.0 kB", "1.0 KiB")
	q(999400, "999 kB", "976 KiB")
	// rounding up must not give a value that is 1000 or 1024 of the unit
	q(999500, "1.0 MB", "976 KiB")
	q(999999, "1.0 MB", "977 KiB")
	q(1048000, "1.0 MB", "1023 KiB")
	q(1048064, "1.0 MB", "1.0 MiB")
	q(1048575, "1.0 MB", "1.0 MiB")
	q(999999999, "1.0 GB", "954 MiB")
	q(1<<30-1, "1.1 GB", "1.0 GiB")
}

func TestNegativeSize(t *testing.T) {
	q := func(actual, expected string) {
		if diff := cmp.Diff(expected, actual); diff != "" {
			t.Fatalf("Unexpected size: %s", diff)
		}
	}
	q(Size(-5), "-5 B")
	q(Size(int8(-128)), "-128 B")
	q(Size(-999999), "-1.0 MB")
	q(Size(-1048575, SizeOptions{Base: 1024}), "-1.0 MiB")
	q(Size(-2500.0), "-2.5 kB")
}
