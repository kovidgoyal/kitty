package ignorefiles

import (
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"sync"
)

var _ = fmt.Print

type IgnoreFile interface {
	Len() int // number of rules
	LoadString(string) error
	LoadBytes([]byte) error
	LoadLines(...string) error
	LoadFile(io.Reader) error
	LoadPath(string) error

	// relpath is the path relative to the directory containing the ignorefile.
	// When the result is due to a rule matching, linenum_of_matching_rule is
	// >=0 and pattern is the textual representation of the rule, which may be a
	// negated rule. Otherwise linenum_of_matching_rule is -1 and pattern is the
	// empty string. Only relpath itself is matched, not its parent directories,
	// callers are expected to not descend into ignored directories.
	IsIgnored(relpath string, ftype fs.FileMode) (is_ignored bool, linenum_of_matching_rule int, pattern string)
}

func NewGitignore() IgnoreFile { return &Gitignore{} }

var global_gitconfig_excludesfile = sync.OnceValue(get_global_gitconfig_excludesfile)

// The global gitignore, from core.excludesfile or ~/.config/git/ignore. nil if
// it cannot be read or its path is relative, see RelativeGlobalGitignorePath.
var GlobalGitignore = sync.OnceValue(func() IgnoreFile {
	if path := global_gitconfig_excludesfile(); filepath.IsAbs(path) {
		return load_gitignore_file(path)
	}
	return nil
})

// The value of core.excludesfile if it is a relative path, otherwise empty. As
// in git, it is relative to the top of each working tree.
func RelativeGlobalGitignorePath() string {
	if path := global_gitconfig_excludesfile(); !filepath.IsAbs(path) {
		return path
	}
	return ""
}
