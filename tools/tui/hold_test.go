// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package tui

import (
	"fmt"
	"os"
	"testing"
)

var _ = fmt.Print

func TestProcessExitToken(t *testing.T) {
	for _, tc := range []struct{ env, expected string }{
		{"ab12CD", "ab12CD"},
		{"", ""},
		{"ab\x1b\\x", ""},
		{"a:b", ""},
	} {
		t.Setenv(PROCESS_EXIT_TOKEN_ENV_VAR, tc.env)
		if actual := TakeProcessExitToken(); actual != tc.expected {
			t.Fatalf("token for %#v: %#v != %#v", tc.env, actual, tc.expected)
		}
		if _, found := os.LookupEnv(PROCESS_EXIT_TOKEN_ENV_VAR); found {
			t.Fatalf("token for %#v left in the environment", tc.env)
		}
	}
	if actual := TakeProcessExitToken(); actual != "" {
		t.Fatalf("token without env var: %#v", actual)
	}
	if actual, expected := ProgramStatusProcessExited(256, "ab12"), "\x1b]7501;process-exited:status=256:token=ab12\x1b\\"; actual != expected {
		t.Fatalf("%#v != %#v", actual, expected)
	}
	if actual, expected := ProgramStatusProcessExited(9, ""), PROGRAM_STATUS_PROCESS_EXITED; actual != expected {
		t.Fatalf("%#v != %#v", actual, expected)
	}
}
