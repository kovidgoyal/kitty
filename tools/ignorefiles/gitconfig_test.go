package ignorefiles

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

var _ = fmt.Print

func TestGitconfigIncludes(t *testing.T) {
	tdir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", tdir)
	t.Setenv("XDG_CONFIG_HOME", tdir+"/xdg")
	hostname, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	repo := GitRepository{Worktree: tdir + "/work/proj", GitDir: tdir + "/work/proj/.git", CommonDir: tdir + "/work/proj/.git"}
	if err = os.MkdirAll(repo.GitDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(tdir+"/work", tdir+"/link"); err != nil {
		t.Fatal(err)
	}
	const gc = "/cfg/gitconfig"
	files := map[string]string{
		"/cfg/hit":                 "[core]\nexcludesfile = /hit\n",
		tdir + "/hit":              "[core]\nexcludesfile = /home-hit\n",
		"/cfg/sub/outer":           "[include]\npath = inner\n",
		"/cfg/sub/inner":           "[core]\nexcludesfile = /inner\n",
		"/cfg/loop":                "[include]\npath = loop\npath = loop\n[core]\nexcludesfile = /loop\n",
		"/cfg/remote":              "[remote \"x\"]\nurl = from-include\n",
		repo.GitDir + "/HEAD":      "ref: refs/heads/feature/a/b\n",
		repo.CommonDir + "/config": "[remote \"origin\"]\nurl = https://example.com/org/repo\n",
	}
	read_file := func(path string) ([]byte, error) {
		if data, found := files[path]; found {
			return []byte(data), nil
		}
		return nil, fs.ErrNotExist
	}
	check := func(config, expected string) {
		t.Helper()
		files[gc] = config
		if actual := get_global_gitconfig_excludesfile(repo, read_file, "", gc); actual != expected {
			t.Fatalf("incorrect excludes file for config: %#v: %#v != %#v", config, actual, expected)
		}
	}
	unset := tdir + "/xdg/git/ignore"
	for config, expected := range map[string]string{
		"[include]\npath = hit\n":                                 "/hit",
		"[Include]\nPath = /cfg/hit\n":                            "/hit",
		"[include]\npath = ~/hit\n":                               "/home-hit",
		"[include]\npath = sub/outer\n":                           "/inner",
		"[include]\npath = missing\n":                             unset,
		"[include]\npath = loop\n":                                "/loop",
		"[include \"x\"]\npath = hit\n":                           unset,
		"[include]\npath = hit\n[core]\nexcludesfile = /after\n":  "/after",
		"[core]\nexcludesfile = /before\n[include]\npath = hit\n": "/hit",
		"[include]\npath = remote\n[includeIf \"hasconfig:remote.*.url:from-include\"]\npath = hit\n": "/hit",
	} {
		check(config, expected)
	}
	for condition, matches := range map[string]bool{
		"gitdir:" + repo.GitDir:                         true,
		"gitdir:" + tdir + "/work/":                     true,
		"gitdir:~/work/":                                true,
		"gitdir:proj/.git":                              true,
		"gitdir:Proj/.git":                              false,
		"gitdir/i:Proj/.git":                            true,
		"gitdir:proj":                                   false,
		"gitdir:*/.git":                                 true,
		"gitdir:~/*/.git":                               false,
		"gitdir:~/**/.git":                              true,
		"worktree:" + repo.Worktree:                     true,
		"worktree:" + repo.Worktree + "/":               false, // matches only things inside the worktree
		"worktree/i:~/WORK/":                            true,
		"worktree:p[!a]oj":                              true,
		"worktree:p[[:digit:]]oj":                       false,
		"worktree:" + repo.GitDir:                       false,
		"onbranch:feature/":                             true,
		"onbranch:feature/*":                            false,
		"onbranch:feature/**":                           true,
		"onbranch:main":                                 false,
		"hostname:" + hostname:                          true,
		"hostname:not-" + hostname:                      false,
		"hasconfig:remote.*.url:https://example.com/**": true,
		"hasconfig:remote.*.url:https://example.com/*":  false,
		"hasconfig:remote.*.url:**\\\\/repo":            true,
		"unknown:x":                                     false,
	} {
		expected := unset
		if matches {
			expected = "/hit"
		}
		check(fmt.Sprintf("[includeIf \"%s\"]\npath = hit\n", condition), expected)
	}
	// patterns relative to the config file and symlinked repositories
	write := func(path, data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(tdir+"/work/config", "[includeIf \"gitdir:./proj/\"]\npath = /cfg/hit\n")
	// only to make the file resolvable, it is read with read_file
	files[tdir+"/work/config"] = "[includeIf \"gitdir:./proj/\"]\npath = /cfg/hit\n"
	check("[include]\npath = "+tdir+"/work/config\n", "/hit")
	repo = GitRepository{Worktree: tdir + "/link/proj", GitDir: tdir + "/link/proj/.git"}
	check("[includeIf \"gitdir:~/work/\"]\npath = /cfg/hit\n", "/hit")
	check("[includeIf \"gitdir:~/link/\"]\npath = /cfg/hit\n", "/hit")
	check("[includeIf \"worktree:~/work/\"]\npath = /cfg/hit\n", "/hit")
}
