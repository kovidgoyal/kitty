// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package diff

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

// The hunks must be of the files as they are drawn, but git converts the files
// before comparing them as specified by their attributes, for example with
// clean filters or line ending normalization. There is no command line flag to
// turn that off, so run git with a private git directory, whose
// info/attributes overrides all other attribute files.
const git_attributes_override = "* -filter -text -ident !eol !working-tree-encoding\n"

type isolated_git_dir struct {
	path   string
	config []string // -c arguments for the settings lost with the repository config
}

// Only set when diffing with GIT_DIFF, a diff command specified by the user is
// run unchanged.
var isolated_git *isolated_git_dir

// The repository config is not read when using a private git directory, so
// pass on the settings from it that change how the diff is laid out.
func git_config_to_preserve(git string) (ans []string, err error) {
	c := exec.Command(git, "config", "-z", "--get-regexp", `^diff\.(.*\.)?(algorithm|indentheuristic|interhunkcontext|xfuncname)$`)
	output, err := c.Output()
	if err != nil {
		var e *exec.ExitError
		if errors.As(err, &e) && e.ExitCode() == 1 { // no matching settings
			return nil, nil
		}
		return nil, fmt.Errorf("Failed to read the git config with error: %w", err)
	}
	for entry := range strings.SplitSeq(string(output), "\x00") {
		if entry == "" {
			continue
		}
		// a key without a value is a boolean that is true
		key, value, has_value := strings.Cut(entry, "\n")
		if has_value {
			key += "=" + value
		}
		ans = append(ans, "-c", key)
	}
	return
}

// new_isolated_git_dir uses a fixed location in the cache directory, as a
// temporary directory would be left behind when the kitten is killed.
func new_isolated_git_dir(git string) (*isolated_git_dir, error) {
	config, err := git_config_to_preserve(git)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(utils.CacheDir(), "diff-kitten-git-dir")
	// the minimum needed for git to accept this as a git directory
	for _, name := range []string{"info", "objects", "refs"} {
		if err = os.MkdirAll(filepath.Join(path, name), 0o700); err != nil {
			return nil, err
		}
	}
	for name, data := range map[string]string{
		"HEAD":            "ref: refs/heads/main\n",
		"info/attributes": git_attributes_override,
	} {
		// atomic as other instances of the kitten could be using these files
		if err = utils.AtomicUpdateFile(filepath.Join(path, name), strings.NewReader(data), 0o600); err != nil {
			return nil, err
		}
	}
	return &isolated_git_dir{path: path, config: config}, nil
}

// apply changes c, which must be a git diff command, to use this git directory.
func (self *isolated_git_dir) apply(c *exec.Cmd) {
	c.Args = slices.Insert(c.Args, 1, self.config...)
	env := slices.DeleteFunc(c.Environ(), func(x string) bool {
		// needs objects that are not present in the private git directory
		return strings.HasPrefix(x, "GIT_ATTR_SOURCE=")
	})
	// GIT_COMMON_DIR is where info/attributes is read from, if set
	c.Env = append(env, "GIT_DIR="+self.path, "GIT_COMMON_DIR="+self.path)
}
