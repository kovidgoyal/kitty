// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package edit_in_kitty

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/kovidgoyal/kitty/tools/cli"
)

var _ = fmt.Print

func TestEditInKittyLaunchArgs(t *testing.T) {
	cmd := EntryPoint(cli.NewRootCommand())
	for _, x := range [][2][]string{
		{{"f.txt"}, {"f.txt"}},
		{{"--max-file-size", "20", "f.txt"}, {"f.txt"}},
		{{"--max-file-size=20", "+3", "f.txt"}, {"+3", "f.txt"}},
		{{"--title", "x", "--max", "20", "--hold", "f.txt"}, {"--title", "x", "--hold", "f.txt"}},
		{{"--type=tab", "--max-file-size", "20", "--hold=yes", "f.txt"}, {"--type=tab", "--hold=yes", "f.txt"}},
		{{"--title", "--max-file-size", "f.txt"}, {"--title", "--max-file-size", "f.txt"}},
		{{"--", "--max-file-size"}, {"--", "--max-file-size"}},
		{{"--window_title", "a_b", "--s=padding=1", "--dont_take", "f.txt"}, {"--window-title", "a_b", "--spacing=padding=1", "--dont-take-focus", "f.txt"}},
	} {
		if diff := cmp.Diff(x[1], launch_args(cmd, x[0])); diff != "" {
			t.Fatalf("Wrong launch args for %#v:\n%s", x[0], diff)
		}
	}
}

func TestEditInKittyParseToken(t *testing.T) {
	data_type, payload := parse_reply([]byte("TOKEN;MTIz"))
	if token, ok := parse_token(payload); data_type != "TOKEN" || !ok || token != "123" {
		t.Fatalf("Failed to parse the token reply: %#v %#v %v", data_type, token, ok)
	}
	for _, bad := range []string{"", "!!!", "YWJj", "LTE="} {
		if token, ok := parse_token([]byte(bad)); ok {
			t.Fatalf("Accepted an invalid token: %#v from %#v", token, bad)
		}
	}
}

func TestEditInKittyReplies(t *testing.T) {
	var written []string
	h := reply_handler{on_data: func(_ string, data []byte) error {
		written = append(written, string(data))
		return nil
	}}
	check := func(data_type, payload string, expected_done, expected_error bool) {
		t.Helper()
		done, _, err := h.handle(data_type, []byte(payload))
		if done != expected_done || (err != nil) != expected_error {
			t.Fatalf("Unexpected result for %s %s: %v %v", data_type, payload, done, err)
		}
	}
	check("TOKEN", "MTIz", false, false)
	check("FOO", "", false, false)
	check("UPDATE", "!!!", false, false)
	check("DONE", "MA==", true, true)
	// a later update replaces the corrupted one
	check("UPDATE", "eA==", false, false)
	check("DONE", "MA==", true, false)
	if diff := cmp.Diff([]string{"x"}, written); diff != "" {
		t.Fatalf("Wrong data written:\n%s", diff)
	}
}

func TestEditInKittyFailedSaves(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	path := filepath.Join(t.TempDir(), "missing", "file")
	s := file_saver{path: path, perm: 0o640}
	check := func(path, expected string) {
		t.Helper()
		if data, err := os.ReadFile(path); err != nil || string(data) != expected {
			t.Fatalf("Unexpected contents of %s: %#v (%v)", path, string(data), err)
		}
	}
	// failed saves keep the latest data in a single temporary file
	for _, data := range []string{"first edit", "second"} {
		if err := s.save("UPDATE", []byte(data)); err != nil {
			t.Fatal(err)
		}
		check(s.recovery_path, data)
		if s.err == nil || !strings.Contains(s.err.Error(), s.recovery_path) {
			t.Fatalf("The temporary file is not in the error: %v", s.err)
		}
	}
	recovery_path := s.recovery_path
	// the copy from an earlier save is kept if a new one cannot be written
	tmpdir := os.Getenv("TMPDIR")
	t.Setenv("TMPDIR", path)
	if err := s.save("UPDATE", []byte("lost")); err == nil || !strings.Contains(err.Error(), recovery_path) {
		t.Fatalf("The earlier temporary file is not in the error: %v", err)
	}
	check(recovery_path, "second")
	t.Setenv("TMPDIR", tmpdir)
	if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.save("UPDATE", []byte("third")); err != nil || s.err != nil {
		t.Fatal(err, s.err)
	}
	check(path, "third")
	if _, err := os.Stat(recovery_path); !os.IsNotExist(err) {
		t.Fatalf("The temporary file was not removed: %v", err)
	}
}
