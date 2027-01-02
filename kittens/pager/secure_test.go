// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var _ = fmt.Print

func TestDisabledFeatures(t *testing.T) {
	all := ^secure_feature(0)
	for _, tc := range []struct {
		lesssecure, pagersecure, allow string
		expected                       secure_feature
		message                        string
	}{
		{"", "", "shell", 0, ""},
		// PAGERSECURE, alone or with LESSSECURE, is the same as LESSSECURE
		{"", "1", "", all, ""},
		{"", "0", "shell", all &^ feature_shell, ""},
		{"1", "1", "pipe", all &^ feature_pipe, ""},
		// any value is secure, as for less
		{"1", "", "", all, ""},
		{"0", "", "", all, ""},
		{"yes", "", "shell", all &^ feature_shell, ""},
		{"1", "", " shell , pipe,", all &^ (feature_shell | feature_pipe), ""},
		// abbreviations, which must not be those of more than one feature
		{"1", "", "sh,exa,logf,o", all &^ (feature_shell | feature_examine | feature_logfile | feature_osc8), ""},
		{"1", "", "e,less,stop", all &^ feature_stop, `LESSSECURE_ALLOW: ambiguous name "e", ambiguous name "less"`},
		{"1", "", "SHELL,lesskey", all &^ feature_lesskey, `LESSSECURE_ALLOW: invalid name "SHELL"`},
	} {
		got, message := disabled_features(tc.lesssecure, tc.pagersecure, tc.allow)
		if got != tc.expected || message != tc.message {
			t.Fatalf("LESSSECURE=%q PAGERSECURE=%q LESSSECURE_ALLOW=%q disabled %b instead of %b, with the message: %q", tc.lesssecure, tc.pagersecure, tc.allow, got, tc.expected, message)
		}
	}
}

func TestSecureMode(t *testing.T) {
	a := numbered_app(t, 50, 20, 5)
	a.disabled, _ = disabled_features("1", "", "")
	a.input_path = "some file"
	a.set_files([]string{"some file", "other file"})
	a.run_suspended = func(func() error) error {
		t.Fatal("a program was run in secure mode")
		return nil
	}
	a.terminal_for_commands = func() (io.ReadWriteCloser, error) {
		t.Fatal("a program was run in secure mode")
		return nil, nil
	}
	expect_disabled := func(what string) {
		t.Helper()
		if a.message != disabled_message || a.prompt != nil || a.key_reader != nil {
			t.Fatalf("%s was not disabled, the message is: %q", what, a.message)
		}
	}
	for _, key := range []string{"!", "|", "s"} {
		press(t, a, key)
		expect_disabled(key)
	}
	dir := t.TempDir()
	command := func(text string) {
		t.Helper()
		press(t, a, ":")
		if err := a.on_text(text, false, false); err != nil {
			t.Fatal(err)
		}
		press(t, a, "enter")
		expect_disabled(":" + text)
	}
	for _, cmd := range []string{"w", "sa", "wq"} {
		path := filepath.Join(dir, cmd)
		command(cmd + " " + path)
		if _, err := os.Stat(path); err == nil {
			t.Fatalf(":%s wrote the file", cmd)
		}
	}
	command("e " + filepath.Join(dir, "x"))
	command("e")
	command("sus")
	command("st")
	if len(a.files.files) != 2 {
		t.Fatalf("the files are: %v", a.files_text())
	}
	// they are disabled without the keys that type them too
	if err := a.run_shell_command("echo hello", nil); err != nil {
		t.Fatal(err)
	}
	expect_disabled("running a shell command")
	if err := a.save("x"); err != nil {
		t.Fatal(err)
	}
	expect_disabled("saving")
	if err := a.edit_file(filepath.Join(dir, "x")); err != nil {
		t.Fatal(err)
	}
	expect_disabled("reading another file")
	if handled, err := a.on_stop(); err != nil || !handled {
		t.Fatalf("suspending was not disabled: %v", err)
	}
	// nor can they be used in the help, which tells of it, rather than the pager
	press(t, a, "f1", "!")
	if h := a.help; h == nil || h.message != disabled_message || h.prompt != nil {
		t.Fatal("! was not disabled in the help")
	}
	a.message = ""
	if handled, err := a.on_stop(); err != nil || !handled || a.help.message != disabled_message || a.message != "" {
		t.Fatalf("suspending was not disabled in the help: %v %q", err, a.message)
	}
	press(t, a, "q")
	// the help does not list them
	ht := help_text(a.conf, a.disabled)
	for _, text := range []string{KeyboardShortcutTitles["shell_command"], KeyboardShortcutTitles["pipe"], KeyboardShortcutTitles["save"], ":w[rite]", ":e[dit]", ":sus[pend]", ":wq [path]"} {
		if strings.Contains(ht, text) {
			t.Fatalf("the help lists %q in secure mode", text)
		}
	}
	if full := help_text(a.conf, 0); !strings.Contains(full, ":e[dit]") || !strings.Contains(full, KeyboardShortcutTitles["shell_command"]) {
		t.Fatalf("the help does not list everything outside secure mode")
	}
	// links are opened by the terminal, rather than by a program
	a.open_link_with = "program-that-does-not-exist"
	a.open_url_support = open_url_unsupported
	if _, err := a.open_url("https://example.com", "x", 1); err == nil || err.Error() != "The terminal cannot open links" {
		t.Fatalf("the link was not opened by the terminal: %v", err)
	}
	// unless allowed
	a.disabled, _ = disabled_features("1", "", "osc8")
	a.open_link_with = "true"
	if msg, err := a.open_url("https://example.com", "x", 1); err != nil || msg != "Opened https://example.com" {
		t.Fatalf("the link was not opened with the program: %q %v", msg, err)
	}
	a.disabled, _ = disabled_features("1", "", "shell,stop")
	press(t, a, "!")
	if a.prompt == nil || a.prompt.kind != '!' {
		t.Fatalf("! is disabled when allowed, the message is: %q", a.message)
	}
	press(t, a, "esc", "|")
	expect_disabled("| when only the shell is allowed")
	if handled, err := a.on_stop(); err != nil || handled {
		t.Fatalf("suspending is disabled when allowed: %v", err)
	}
}
