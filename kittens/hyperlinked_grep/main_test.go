// License: GPLv3 Copyright: 2023, Kovid Goyal, <kovid at kovidgoyal.net>

package hyperlinked_grep

import (
	"fmt"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/kovidgoyal/kitty/tools/utils/shlex"
)

var _ = fmt.Print

func TestRgArgParsing(t *testing.T) {
	if RgExe() == "rg" {
		t.Skip("Skipping as rg not found in PATH")
	}

	check_failure := func(args ...string) {
		_, _, _, err := parse_args(args...)
		if err == nil {
			t.Fatalf("No error when parsing: %#v", args)
		}
	}
	check_failure("--kitten", "xyz")
	check_failure("--kitten", "xyz=1")

	check_kitten_opts := func(matching, context, headers bool, args ...string) {
		_, _, kitten_opts, err := parse_args(args...)
		if err != nil {
			t.Fatalf("error when parsing: %#v: %s", args, err)
		}
		if matching != kitten_opts.matching_lines {
			t.Fatalf("Matching lines not correct for: %#v", args)
		}
		if context != kitten_opts.context_lines {
			t.Fatalf("Context lines not correct for: %#v", args)
		}
		if headers != kitten_opts.file_headers {
			t.Fatalf("File headers not correct for: %#v", args)
		}
	}
	check_kitten_opts(true, true, true)
	check_kitten_opts(false, false, false, "--kitten", "hyperlink=none")
	check_kitten_opts(false, false, true, "--kitten", "hyperlink=none", "--count", "--kitten=hyperlink=file_headers")
	check_kitten_opts(false, false, true, "--kitten", "hyperlink=none,file_headers")
	check_kitten_opts(true, false, false, "--kitten", "hyperlink=matching_lines")
	check_kitten_opts(true, false, false, "--kitten=hyperlink=matching_lines")
	check_kitten_opts(false, true, false, "--kitten", "hyperlink=context_lines")
	check_kitten_opts(false, false, true, "--kitten", "hyperlink=file_headers")
	check_kitten_opts(false, true, true, "--kitten", "hyperlink=file_headers,context_lines")
	check_kitten_opts(true, false, true, "--kitten", "hyperlink=matching_lines", "--kitten", "hyperlink=file_headers")
	check_kitten_opts(true, false, true, "--kitten", "hyperlink=matching_lines", "-C1", "--kitten=hyperlink=file_headers")
	check_kitten_opts(true, true, true, "--kitten", "hyperlink=matching_lines,all")
	check_kitten_opts(true, true, true, "--kitten", "hyperlink=all")
	check_kitten_opts(false, true, false, "--kitten", "hyperlink=matching_lines,none,context_lines")
	check_kitten_opts(false, false, false, "--kitten", "hyperlink=matching_lines", "--kitten", "hyperlink=none")
	check_failure("--kitten", "hyperlink=")
	check_failure("--kitten", "hyperlink=matching_lines,xyz")

	check_delegation := func(expected bool, args ...string) {
		delegate_to_rg, _, _, err := parse_args(args...)
		if err != nil {
			t.Fatalf("error when parsing: %#v: %s", args, err)
		}
		if expected != delegate_to_rg {
			t.Fatalf("delegate_to_rg not correct for: %#v", args)
		}
	}
	check_delegation(false)
	check_delegation(true, "--kitten", "hyperlink=none")
	check_delegation(false, "--kitten", "hyperlink=none,file_headers")
	check_delegation(false, "--kitten", "hyperlink=none", "--kitten", "hyperlink=matching_lines")
	check_delegation(true, "--json", "abcd")
	check_delegation(true, "--pcre2-version")
	check_delegation(true, "--generate", "man")
	check_delegation(true, "--generate=man")
	check_delegation(false, "-e", "--json")

	check_kitten_opts = func(with_filename, heading, line_number bool, args ...string) {
		_, _, kitten_opts, err := parse_args(args...)
		if err != nil {
			t.Fatalf("error when parsing: %#v: %s", args, err)
		}
		if with_filename != kitten_opts.with_filename {
			t.Fatalf("with_filename not correct for: %#v", args)
		}
		if heading != kitten_opts.heading {
			t.Fatalf("heading not correct for: %#v", args)
		}
		if line_number != kitten_opts.line_number {
			t.Fatalf("line_number not correct for: %#v", args)
		}
	}

	check_kitten_opts(true, true, true)
	check_kitten_opts(true, false, true, "--no-heading")
	check_kitten_opts(true, true, true, "--no-heading", "--pretty")
	check_kitten_opts(true, true, true, "--no-heading", "--heading")

	check_args := func(args, expected string) {
		a, err := shlex.Split(args)
		if err != nil {
			t.Fatal(err)
		}
		_, actual, _, err := parse_args(a...)
		if err != nil {
			t.Fatalf("error when parsing: %#v: %s", args, err)
		}
		ex, err := shlex.Split(expected)
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff(ex, actual); diff != "" {
			t.Fatalf("args not correct for %s\n%s", args, diff)
		}
	}
	check_args("--count --max-depth 10 --XxX yyy abcd", "--count --max-depth 10 --XxX yyy abcd")
	check_args("--max-depth=10 --kitten hyperlink=none abcd", "--max-depth=10 abcd")
	check_args("-m 10 abcd", "--max-count 10 abcd")
	check_args("-nm 10 abcd", "-n --max-count 10 abcd")
	check_args("-mn 10 abcd", "--max-count n 10 abcd")
	check_args("-efoo a", "--regexp foo a")
	check_args("-nefoo a", "-n --regexp foo a")
	check_args("-e-f a", "--regexp -f a")
	check_args("-eπ a", "--regexp π a")
	check_args("-e=foo a", "--regexp foo a")
	check_args("-e==foo a", "--regexp =foo a")
	check_args("-e= a", "--regexp '' a")
	check_args("'-g*.txt' foo .", "--glob '*.txt' foo .")
	check_args("foo - a", "foo - a")
	check_args("-e - a", "--regexp - a")
	check_args("'-n?' foo", "'-n?' foo")
	check_args("foo -- -n -", "foo -- -n -")
}
