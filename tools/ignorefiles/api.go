package ignorefiles

import (
	"fmt"
	"io"
	"io/fs"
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

// The global gitignore from ~/.config/git/ignore
var GlobalGitignore = sync.OnceValue(func() IgnoreFile {
	return get_global_gitignore()
})
