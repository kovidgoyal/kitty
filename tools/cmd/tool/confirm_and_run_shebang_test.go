package tool

import (
	"strings"
	"testing"
)

func TestReadShebangLine(t *testing.T) {
	long := strings.Repeat("a", 100*1024)
	for _, x := range []struct{ data, expected string }{
		{"", ""}, {"#", ""}, {"\n#!/bin/sh", ""}, {"#!/bin/sh", "#!/bin/sh"}, {"#!/bin/sh -e\r\necho", "#!/bin/sh -e\r\n"},
		{long, ""}, {"#!" + long + "\nx", "#!" + long + "\n"},
	} {
		if actual, err := read_shebang_line(strings.NewReader(x.data)); err != nil || actual != x.expected {
			t.Fatalf("Unexpected first line for a file of %d bytes: %.40q != %.40q, error: %v", len(x.data), actual, x.expected, err)
		}
	}
}
