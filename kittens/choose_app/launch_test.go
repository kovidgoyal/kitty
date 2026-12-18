// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package choose_app

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/kovidgoyal/kitty/tools/utils"
)

type launched struct {
	Argv []string
	Cwd  string
	Env  []string
}

func TestOpenTargets(t *testing.T) {
	tdir := t.TempDir()
	w := func(path, text string) string {
		write_test_file(t, filepath.Join(tdir, path), text)
		return filepath.Join(tdir, path)
	}
	w("sys/applications/viewer.desktop", "[Desktop Entry]\nType=Application\nName=Viewer\nExec=viewer %f\nPath=/viewer/dir\nMimeType=application/pdf;\n")
	w("sys/applications/editor.desktop", "[Desktop Entry]\nType=Application\nName=Editor\nExec=editor %F\nTerminal=true\n")
	w("config/mimeapps.list", "[Default Applications]\napplication/pdf=viewer.desktop\n")
	db := new_app_database(&XDGDirs{
		DataHome: filepath.Join(tdir, "home"), ConfigHome: filepath.Join(tdir, "config"),
		DataDirs: []string{filepath.Join(tdir, "sys")},
	}, func(m string) []string { return []string{m} })
	store, err := LoadChoiceStore(filepath.Join(tdir, "choices.json"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := NewConfig()
	cfg.Open_with = []string{"ext:png imv %F", "ext:md terminal:nvim"}
	settings, err := settings_from_config(cfg)
	if err != nil {
		t.Fatal(err)
	}
	r := &Resolver{Settings: settings, Store: store, DB: db}
	a_pdf, b_pdf := w("files/a.pdf", ""), w("files/b.pdf", "")
	a_png, b_png := w("files/a.png", ""), w("files/b.png", "")
	a_md := w("files/a.md", "")
	a_txt, b_txt := w("files/a.kt-unknown-ext", ""), w("files/b.kt-unknown-ext", "")
	targets := func(paths ...string) (ans []Target) {
		for _, p := range paths {
			ans = append(ans, Target{Path: p})
		}
		return
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	kitty := utils.KittyExe()

	var runs []launched
	run := func(argv []string, cwd string, env []string) error {
		runs = append(runs, launched{argv, cwd, env})
		return nil
	}
	var asked [][]Target
	answer := &Result{Choice: ChoiceForDesktopID("editor")}
	ask := func(t []Target) (*Result, error) {
		asked = append(asked, t)
		return answer, nil
	}
	reset := func() { runs, asked = nil, nil }
	no_activate := func(string, []string, string) error {
		t.Fatalf("D-Bus activation used for an application that does not support it")
		return nil
	}
	l := launchers{run: run, activate: no_activate}

	// Files are grouped by application, single file applications are run
	// once per file and terminal programs run in kitty
	if err = open_targets(r, targets(a_pdf, a_png, b_pdf, b_png, a_md), false, ask, l); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]launched{
		{[]string{"viewer", a_pdf}, "/viewer/dir", nil}, {[]string{"viewer", b_pdf}, "/viewer/dir", nil},
		{[]string{"imv", a_png, b_png}, cwd, nil},
		{[]string{kitty, "--", "nvim", a_md}, cwd, nil},
	}, runs); diff != "" {
		t.Fatalf("Incorrect launches:\n%s", diff)
	}
	if len(asked) != 0 {
		t.Fatalf("Asked when all files were known: %v", asked)
	}

	// Unknown files are asked about once per MIME type
	reset()
	if err = open_targets(r, targets(a_txt, a_pdf, b_txt), false, ask, l); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([][]Target{targets(a_txt, b_txt)}, asked); diff != "" {
		t.Fatalf("Incorrect questions:\n%s", diff)
	}
	if diff := cmp.Diff([]launched{
		{[]string{"viewer", a_pdf}, "/viewer/dir", nil},
		{[]string{kitty, "--", "editor", a_txt, b_txt}, cwd, nil},
	}, runs); diff != "" {
		t.Fatalf("Incorrect launches after asking:\n%s", diff)
	}

	// Always asking
	reset()
	if err = open_targets(r, targets(a_pdf), true, ask, l); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || len(runs) != 1 || runs[0].Argv[2] != "editor" {
		t.Fatalf("Did not ask when always asking: %v %v", asked, runs)
	}

	// A custom terminal
	reset()
	settings.Terminal = "foot -e"
	if err = open_targets(r, targets(a_md), false, ask, l); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]string{"foot", "-e", "nvim", a_md}, runs[0].Argv); diff != "" {
		t.Fatalf("Incorrect command with custom terminal:\n%s", diff)
	}
	settings.Terminal = "kitty"

	// Failures, with exit codes like xdg-open
	exit_code := func(err error) int {
		var oe *open_error
		if errors.As(err, &oe) {
			return oe.exit_code
		}
		return -1
	}
	reset()
	err = open_targets(r, targets(a_pdf, filepath.Join(tdir, "missing.pdf")), false, ask, l)
	if exit_code(err) != exit_missing_file || !strings.Contains(err.Error(), "missing.pdf") || len(runs) != 0 {
		t.Fatalf("Missing file not reported correctly: %v %v", err, runs)
	}
	reset()
	answer = nil
	err = open_targets(r, targets(a_txt, a_pdf), false, ask, l)
	if exit_code(err) != exit_no_app || len(runs) != 1 {
		t.Fatalf("Cancelling not reported correctly, or known files not opened: %v %v", err, runs)
	}
	reset()
	err = open_targets(r, targets(a_pdf), false, ask, launchers{run: func([]string, string, []string) error { return errors.New("boom") }, activate: no_activate})
	if exit_code(err) != exit_launch_error || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("Launch failure not reported correctly: %v", err)
	}
	reset()
	err = open_targets(r, targets(a_txt), false, func([]Target) (*Result, error) { return nil, errors.New("no panel") }, l)
	if exit_code(err) != exit_no_app || !strings.Contains(err.Error(), "no panel") {
		t.Fatalf("Ask failure not reported correctly: %v", err)
	}
	// The activation token from asking is used for the first command only,
	// and not for applications launched without asking
	reset()
	answer = &Result{Choice: ChoiceForDesktopID("viewer"), ActivationToken: "tok"}
	if err = open_targets(r, targets(a_txt, b_txt, a_png), false, ask, l); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]launched{
		{[]string{"imv", a_png}, cwd, nil},
		{[]string{"viewer", a_txt}, "/viewer/dir", []string{"XDG_ACTIVATION_TOKEN=tok"}},
		{[]string{"viewer", b_txt}, "/viewer/dir", nil},
	}, runs); diff != "" {
		t.Fatalf("Incorrect use of activation token:\n%s", diff)
	}
	// URLs are not checked for existence
	reset()
	answer = &Result{Choice: Choice{Cmdline: []string{"browser", "%u"}}}
	if err = open_targets(r, []Target{{URL: "https://example.com"}}, false, ask, l); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]string{"browser", "https://example.com"}, runs[0].Argv); diff != "" {
		t.Fatalf("Incorrect command for URL:\n%s", diff)
	}
}

func TestLaunchDetached(t *testing.T) {
	tdir := t.TempDir()
	out := filepath.Join(tdir, "out")
	if err := launch_detached([]string{"sh", "-c", "echo $PWD $KT_TEST_VAR > out.tmp; mv out.tmp out"}, tdir, []string{"KT_TEST_VAR=val"}); err != nil {
		t.Fatal(err)
	}
	if err := launch_detached([]string{filepath.Join(tdir, "nonexistent-program")}, tdir, nil); err == nil {
		t.Fatalf("Launching a non-existent program did not fail")
	}
	// On macOS the temp dir is under /var which is a symlink to /private/var
	// and $PWD in the child is the resolved path
	rtdir, err := filepath.EvalSymlinks(tdir)
	if err != nil {
		t.Fatal(err)
	}
	for range 500 {
		if data, err := os.ReadFile(out); err == nil {
			if q := strings.TrimSpace(string(data)); q != tdir+" val" && q != rtdir+" val" {
				t.Fatalf("Program not run in the correct directory or environment: %s", data)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("Detached program did not run")
}

func TestCommandDesktopFiles(t *testing.T) {
	tdir := t.TempDir()
	dirs := &XDGDirs{DataHome: filepath.Join(tdir, "home"), DataDirs: []string{filepath.Join(tdir, "sys")}, ConfigHome: filepath.Join(tdir, "config")}
	target := Target{Path: "/some dir/a file.txt"}
	t.Setenv("KT_TEST_PROGRAM", "prog 100%")
	ids := utils.NewSet[string]()
	// the command lines are shell words, so quote the arguments
	words := func(argv ...string) []string { return utils.Map(quote_shell_word, argv) }
	for _, c := range []Choice{
		{Cmdline: words("nvim", "-R"), Terminal: true},
		{Cmdline: words("sh", "-c", `echo "$1" \ $HOME `+"`x`"+` 'q' # (y) > z; a|b & c*?~<`, "sh", "%F")},
		{Cmdline: words("my viewer", "--title=%c", "", "%u")},
		{Cmdline: words("multi\nline\targ", "%f")},
		{Cmdline: []string{"$KT_TEST_PROGRAM", `"${KT_TEST_ARG:-a b}"`, "%u"}},
	} {
		id, err := WriteCommandDesktopFile(dirs, c)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(id, command_desktop_file_prefix) || ids.Has(id) {
			t.Fatalf("Invalid or duplicate desktop file id: %s", id)
		}
		ids.Add(id)
		if again, err := WriteCommandDesktopFile(dirs, c); err != nil || again != id {
			t.Fatalf("The same command did not give the same desktop file: %s != %s (%v)", again, id, err)
		}
		e, err := ParseDesktopFile(filepath.Join(dirs.DataHome, "applications", id), nil)
		if err != nil {
			t.Fatal(err)
		}
		if !e.is_launchable() || e.ShouldShow(nil) || e.Terminal != c.Terminal {
			t.Fatalf("Incorrect desktop file for %v: %#v", c, e)
		}
		ce, err := c.Entry(nil)
		if err != nil {
			t.Fatal(err)
		}
		expected, err := ce.Commands(target)
		if err != nil {
			t.Fatal(err)
		}
		e.Name = ce.Name // %c expands to the name, which is the same
		actual, err := e.Commands(target)
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff(expected, actual); diff != "" {
			t.Fatalf("Desktop file for %v does not run the same command:\n%s\nExec=%s", c, diff, e.Exec)
		}
	}
	// The desktop files are found by the application database, but not shown
	db := new_app_database(dirs, func(m string) []string { return []string{m} })
	for id := range ids.Iterable() {
		if db.AppByID(id) == nil {
			t.Fatalf("Desktop file %s not found by the database", id)
		}
	}
	if len(db.AllApps()) != 0 {
		t.Fatalf("Desktop files for commands are shown: %v", db.AllApps())
	}
	if _, err := WriteCommandDesktopFile(dirs, Choice{DesktopID: "x.desktop"}); err == nil {
		t.Fatalf("Creating a desktop file for a desktop id did not fail")
	}
}

//kitty:race
func TestOpenTargetsWait(t *testing.T) {
	tdir := t.TempDir()
	w := func(path, text string) string {
		write_test_file(t, filepath.Join(tdir, path), text)
		return filepath.Join(tdir, path)
	}
	w("sys/applications/org.example.Viewer.desktop", "[Desktop Entry]\nType=Application\nName=Viewer\nExec=viewer %f\nDBusActivatable=true\n")
	w("sys/applications/org.example.NoExec.desktop", "[Desktop Entry]\nType=Application\nName=NoExec\nDBusActivatable=true\n")
	db := new_app_database(&XDGDirs{
		DataHome: filepath.Join(tdir, "home"), ConfigHome: filepath.Join(tdir, "config"),
		DataDirs: []string{filepath.Join(tdir, "sys")},
	}, func(m string) []string { return []string{m} })
	store, err := LoadChoiceStore(filepath.Join(tdir, "choices.json"))
	if err != nil {
		t.Fatal(err)
	}
	settings, err := settings_from_config(NewConfig())
	if err != nil {
		t.Fatal(err)
	}
	r := &Resolver{Settings: settings, Store: store, DB: db}
	a, b := w("files/a.kt-unknown-ext", ""), w("files/b.kt-unknown-ext", "")
	targets := []Target{{Path: a}, {Path: b}}
	var answer Choice
	ask := func([]Target) (*Result, error) { return &Result{Choice: answer}, nil }

	var runs [][]string
	var activated []string
	waited := 0
	run := func(argv []string, cwd string, env []string) error {
		runs = append(runs, argv)
		return nil
	}
	activate := func(bus_name string, uris []string, token string) error {
		activated = append(activated, bus_name)
		return nil
	}
	wait := func() (int, error) { waited++; return 0, nil }
	check := func(l launchers, choice Choice, expected_runs [][]string, expected_activated []string, expected_waits int) {
		t.Helper()
		runs, activated, waited, answer = nil, nil, 0, choice
		if err := open_targets(r, targets, true, ask, l); err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff(expected_runs, runs); diff != "" {
			t.Fatalf("Incorrect launches for %s:\n%s", choice, diff)
		}
		if diff := cmp.Diff(expected_activated, activated); diff != "" {
			t.Fatalf("Incorrect activations for %s:\n%s", choice, diff)
		}
		if waited != expected_waits {
			t.Fatalf("Waited %d times instead of %d for %s", waited, expected_waits, choice)
		}
	}
	viewer, no_exec := ChoiceForDesktopID("org.example.Viewer"), ChoiceForDesktopID("org.example.NoExec")
	// Without waiting, D-Bus is used
	check(launchers{run: run, activate: activate}, viewer, nil, []string{"org.example.Viewer"}, 0)
	// When waiting, the Exec line is used instead of D-Bus, if present
	check(launchers{run: run, activate: activate, wait: wait}, viewer, [][]string{{"viewer", a}, {"viewer", b}}, nil, 1)
	check(launchers{run: run, activate: activate, wait: wait}, no_exec, nil, []string{"org.example.NoExec"}, 1)
	// When using the exit status of programs, the Exec line is still used if present
	check(launchers{run: run, activate: activate, wait: wait, use_exit_status: true}, viewer, [][]string{{"viewer", a}, {"viewer", b}}, nil, 1)
	// but applications that can only be started via D-Bus fail, as their exit status is unavailable
	runs, activated, answer = nil, nil, no_exec
	err = open_targets(r, targets, true, ask, launchers{run: run, activate: activate, wait: wait, use_exit_status: true})
	if oe, ok := errors.AsType[*open_error](err); !ok || oe.exit_code != exit_launch_error || oe.err == nil || !strings.Contains(oe.err.Error(), "D-Bus") {
		t.Fatalf("Expected a launch error for a D-Bus only application when using exit status, got %v", err)
	}
	if len(runs) > 0 || len(activated) > 0 {
		t.Fatalf("D-Bus only application was started when using exit status: %v %v", runs, activated)
	}
	// kitty is asked to exit with the exit status of terminal programs only
	// when it is used, other terminals are run unchanged. On macOS, kitty is
	// also made to quit when its window is closed, so that it can be waited for.
	in_terminal := Choice{Cmdline: []string{"nvim"}, Terminal: true}
	kitty := []string{utils.KittyExe()}
	if runtime.GOOS == "darwin" {
		kitty = append(kitty, "-o", "macos_quit_when_last_window_closed=yes")
	}
	in_kitty := func(flags ...string) [][]string {
		prefix := append(append(slices.Clone(kitty), flags...), "--", "nvim")
		return [][]string{append(slices.Clone(prefix), a), append(slices.Clone(prefix), b)}
	}
	check(launchers{run: run, activate: activate, wait: wait}, in_terminal, in_kitty(), nil, 1)
	check(launchers{run: run, activate: activate, wait: wait, use_exit_status: true}, in_terminal, in_kitty("--exit-code-from-first-window"), nil, 1)
	default_terminal := settings.Terminal
	settings.Terminal = "foot -e"
	check(launchers{run: run, activate: activate, wait: wait, use_exit_status: true}, in_terminal, [][]string{{"foot", "-e", "nvim", a}, {"foot", "-e", "nvim", b}}, nil, 1)
	settings.Terminal = default_terminal

	// Real programs are run concurrently, and waited for. The program for a
	// blocks reading from a FIFO until the program for b writes to it, so
	// this deadlocks unless both run concurrently, and a.out exists only if
	// the program for a was waited for.
	if err := syscall.Mkfifo(filepath.Join(tdir, "files", "fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	l := waiting_launchers(false)
	l.activate = func(string, []string, string) error {
		t.Errorf("D-Bus activation used for a command")
		return nil
	}
	answer = Choice{Cmdline: []string{"sh", "-c", `'case "$1" in *a.*) cat "$(dirname "$1")/fifo" > "$1.out";; *) echo done > "$(dirname "$1")/fifo";; esac'`, "sh", "%f"}}
	done := make(chan error, 1)
	go func() { done <- open_targets(r, targets, true, ask, l) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Programs were not run concurrently")
	}
	if data, err := os.ReadFile(a + ".out"); err != nil || strings.TrimSpace(string(data)) != "done" {
		t.Fatalf("Did not wait for the program to exit: %v %q", err, data)
	}
	// The exit status of the programs does not matter by default
	answer = Choice{Cmdline: []string{"sh", "-c", "'exit 7'"}}
	if err := open_targets(r, targets[:1], true, ask, waiting_launchers(false)); err != nil {
		t.Fatalf("A non-zero exit status caused an error: %v", err)
	}
	// Using the exit status of the programs, the first non-zero one, or 128 +
	// signal number for programs killed by a signal
	exit_status := func(cmdline ...string) int {
		t.Helper()
		answer = Choice{Cmdline: cmdline}
		err := open_targets(r, targets, true, ask, waiting_launchers(true))
		if err == nil {
			return 0
		}
		oe, ok := errors.AsType[*open_error](err)
		if !ok || oe.err != nil {
			t.Fatalf("Unexpected error when using the exit status of programs: %v", err)
		}
		return oe.exit_code
	}
	for _, tc := range []struct {
		script   string
		expected int
	}{
		{`'exit 0'`, 0},
		{`'exit 7'`, 7},
		{`'case "$1" in *b.*) exit 5;; esac'`, 5},
		{`'case "$1" in *b.*) exit 5;; *) exit 3;; esac'`, 3},
		{`'kill -TERM $$'`, 128 + int(syscall.SIGTERM)},
	} {
		if actual := exit_status("sh", "-c", tc.script, "sh", "%f"); actual != tc.expected {
			t.Errorf("Incorrect exit status for %s: %d != %d", tc.script, actual, tc.expected)
		}
	}
	// Failures to launch take precedence over the exit status of programs
	answer = Choice{Cmdline: []string{filepath.Join(tdir, "nonexistent-program")}}
	if err := open_targets(r, targets, true, ask, waiting_launchers(true)); err == nil {
		t.Fatalf("Launching a non-existent program did not fail")
	} else if oe, ok := errors.AsType[*open_error](err); !ok || oe.exit_code != exit_launch_error {
		t.Fatalf("Incorrect exit code for a launch failure: %v", err)
	}
}

func TestOpenTargetsWaitForBundle(t *testing.T) {
	const bundle_path = "/Applications/Viewer.app"
	bundle := ChoiceForDesktopID("org.example.Viewer")
	db := &AppDatabase{by_id: map[string]*DesktopEntry{bundle.DesktopID: {Name: "Viewer", bundle_path: bundle_path}}}
	r := &Resolver{Settings: &Settings{}, DB: db}
	targets := []Target{{URL: "https://example.com"}, {URL: "mailto:user@example.com"}}
	ask := func(group []Target) (*Result, error) {
		if group[0] == targets[0] {
			return &Result{Choice: bundle}, nil
		}
		return &Result{Choice: Choice{Cmdline: []string{"viewer", "%u"}}}, nil
	}
	var runs [][]string
	run := func(argv []string, cwd string, env []string) error {
		runs = append(runs, argv)
		return nil
	}

	l := waiting_launchers(false)
	l.run = run
	if err := open_targets(r, targets[:1], true, ask, l); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([][]string{{"/usr/bin/open", "-W", "-a", bundle_path, targets[0].URL}}, runs); diff != "" {
		t.Fatalf("Incorrect bundle launch when waiting:\n%s", diff)
	}

	runs = nil
	l = waiting_launchers(true)
	l.run = run
	err := open_targets(r, targets, true, ask, l)
	if oe, ok := errors.AsType[*open_error](err); !ok || oe.exit_code != exit_launch_error || oe.err == nil || !strings.Contains(oe.err.Error(), "/usr/bin/open") {
		t.Fatalf("Expected a launch error for the bundle's unavailable exit status, got %v", err)
	}
	if diff := cmp.Diff([][]string{{"viewer", targets[1].URL}}, runs); diff != "" {
		t.Fatalf("Incorrect launches when requesting program exit status:\n%s", diff)
	}
}
