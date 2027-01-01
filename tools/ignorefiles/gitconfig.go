package ignorefiles

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

// The same limit on nested includes as git
const max_include_depth = 10

// Limits the work done for config files that include many other files
const max_config_files = 256

const gitconfig_whitespace = " \t\r"

// GitRepository identifies the repository for which config files are read, as
// it decides which conditional includes apply
type GitRepository struct {
	Worktree  string // the top of the working tree
	GitDir    string // the .git directory of the working tree
	CommonDir string // differs from GitDir only for linked worktrees
}

// A section header such as [name] or [name "subsection"]
var gitconfig_section_pat = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^\[([A-Za-z0-9.\-]*)(?:[ \t]+"((?:[^"\\]|\\.)*)")?\]`)
})

var gitconfig_escape_pat = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`\\(.)`)
})

// parse_gitconfig_value removes the quotes, escapes and trailing comment from
// the value of a git config key, see the Syntax section of man git-config.
// continued is true if raw ends with a backslash that joins the next line to it,
// the lines of a continued value are separated by newlines in raw.
func parse_gitconfig_value(raw string) (value string, continued bool) {
	ans := strings.Builder{}
	in_quotes, length := false, 0 // length excludes trailing unquoted whitespace
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		switch {
		case ch == '"':
			in_quotes = !in_quotes
			length = ans.Len()
			continue
		case !in_quotes && (ch == '#' || ch == ';'):
			return ans.String()[:length], false
		case !in_quotes && (ch == ' ' || ch == '\t' || ch == '\r'):
			if ans.Len() > 0 {
				ans.WriteByte(ch)
			}
			continue
		case ch == '\\':
			if i+1 == len(raw) {
				// as in git, whitespace before the backslash is kept
				return ans.String(), true
			}
			i++
			switch ch = raw[i]; ch {
			case '\n':
				length = ans.Len()
				continue
			case 'n':
				ch = '\n'
			case 't':
				ch = '\t'
			case 'b':
				ch = '\b'
			}
		}
		ans.WriteByte(ch)
		length = ans.Len()
	}
	return ans.String()[:length], false
}

// parse_gitconfig calls callback for every key that has a value. section and
// key are lowercased, subsection is case sensitive.
func parse_gitconfig(data string, callback func(section, subsection, key, value string)) {
	s := utils.NewLineScanner(data)
	section, subsection := "", ""
	for s.Scan() {
		line := strings.TrimLeft(s.Text(), gitconfig_whitespace)
		// a key or more headers can follow a header on the same line
		for {
			m := gitconfig_section_pat().FindStringSubmatch(line)
			if m == nil {
				break
			}
			section, subsection = strings.ToLower(m[1]), gitconfig_escape_pat().ReplaceAllString(m[2], "$1")
			// the deprecated [section.subsection] syntax
			if name, sub, found := strings.Cut(section, "."); found && subsection == "" {
				section, subsection = name, sub
			}
			line = strings.TrimLeft(line[len(m[0]):], gitconfig_whitespace)
		}
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		key, raw, found := strings.Cut(line, "=")
		if !found {
			continue
		}
		// continuation lines are consumed for all keys, so that they are not
		// mistaken for keys or section headers
		value, continued := parse_gitconfig_value(raw)
		for continued && s.Scan() {
			raw += "\n" + s.Text()
			value, continued = parse_gitconfig_value(raw)
		}
		callback(section, subsection, strings.ToLower(strings.TrimSpace(key)), value)
	}
}

// Convert a glob to a regular expression, matching like the wildmatch()
// function of git with the WM_PATHNAME flag. ok is false for globs that can
// never match.
func wildmatch_to_regexp(glob string) (ans string, ok bool) {
	b := strings.Builder{}
	r := []rune(glob)
	for i := 0; i < len(r); i++ {
		switch ch := r[i]; ch {
		case '?':
			b.WriteString(`[^/]`)
		case '*':
			start := i
			for i+1 < len(r) && r[i+1] == '*' {
				i++
			}
			// two or more stars that form a whole path component match any number of them
			whole_component := i > start && (start == 0 || r[start-1] == '/') && (i+1 == len(r) || r[i+1] == '/')
			escaped_slash := i > start && (start == 0 || r[start-1] == '/') && i+2 < len(r) && r[i+1] == '\\' && r[i+2] == '/'
			switch {
			case escaped_slash:
				b.WriteString(`.*`) // unlike **/ this needs the slash
			case !whole_component:
				b.WriteString(`[^/]*`)
			case i+1 == len(r):
				b.WriteString(`.*`)
			default:
				i++ // the following slash
				b.WriteString(`(?:.*/)?`)
			}
		case '[':
			class, end, valid := convert_wildmatch_class(r, i)
			if !valid {
				return "", false
			}
			b.WriteString(class)
			i = end
		case '\\':
			if i+1 == len(r) {
				return "", false
			}
			i++
			b.WriteString(regexp.QuoteMeta(string(r[i])))
		default:
			b.WriteString(regexp.QuoteMeta(string(ch)))
		}
	}
	return b.String(), true
}

// Convert the character class starting at r[start], returning the index of its
// closing bracket. A class never matches a slash.
func convert_wildmatch_class(r []rune, start int) (ans string, end int, ok bool) {
	i := start + 1
	negated := i < len(r) && (r[i] == '!' || r[i] == '^')
	if negated {
		i++
	}
	var ranges [][2]rune
	next := func() (rune, bool) {
		if i < len(r) && r[i] == '\\' {
			i++
		}
		if i >= len(r) {
			return 0, false
		}
		i++
		return r[i-1], true
	}
	for first := true; ; first = false {
		if i >= len(r) {
			return "", 0, false
		}
		if r[i] == ']' && !first {
			break
		}
		if r[i] == '[' && i+1 < len(r) && r[i+1] == ':' {
			if closing := slices.Index(r[i+2:], ']'); closing > 0 && r[i+2+closing-1] == ':' {
				chars, found := posix_character_classes[string(r[i+2:i+2+closing-1])]
				if !found {
					return "", 0, false
				}
				c := []rune(chars)
				for k := 0; k < len(c); k++ {
					if k+2 < len(c) && c[k+1] == '-' {
						ranges = append(ranges, [2]rune{c[k], c[k+2]})
						k += 2
					} else {
						ranges = append(ranges, [2]rune{c[k], c[k]})
					}
				}
				i += 2 + closing + 1
				continue
			}
		}
		lo, valid := next()
		if !valid {
			return "", 0, false
		}
		hi := lo
		if i+1 < len(r) && r[i] == '-' && r[i+1] != ']' {
			i++
			if hi, valid = next(); !valid {
				return "", 0, false
			}
		}
		ranges = append(ranges, [2]rune{lo, hi})
	}
	b := strings.Builder{}
	add := func(lo, hi rune) {
		if lo <= hi {
			fmt.Fprintf(&b, `\x{%x}-\x{%x}`, lo, hi)
		}
	}
	for _, x := range ranges {
		if negated {
			add(x[0], x[1])
		} else {
			add(x[0], min(x[1], '/'-1))
			add(max(x[0], '/'+1), x[1])
		}
	}
	if negated {
		return "[^/" + b.String() + "]", i, true
	}
	if b.Len() == 0 {
		return fmt.Sprintf(`[^\x{0}-\x{%x}]`, unicode.MaxRune), i, true // matches nothing
	}
	return "[" + b.String() + "]", i, true
}

// Match text against literal_prefix followed by glob
func wildmatch(literal_prefix, glob, text string, ignore_case bool) bool {
	expr, ok := wildmatch_to_regexp(glob)
	if !ok {
		return false
	}
	flags := "(?s)"
	if ignore_case {
		flags = "(?is)"
	}
	pat, err := regexp.Compile(flags + "^" + regexp.QuoteMeta(literal_prefix) + expr + "$")
	return err == nil && pat.MatchString(text)
}

// The directory of path with a trailing slash. The path is not cleaned as that
// would resolve .. incorrectly in the presence of symlinks.
func dir_with_slash(path string) string {
	return path[:strings.LastIndexByte(path, '/')+1]
}

type gitconfig_reader struct {
	repo         GitRepository
	read_file    func(path string) ([]byte, error)
	config_files []string // system and global, in the order git reads them
	callback     func(section, subsection, key, value string)
	// set while looking for remote URLs, to evaluate hasconfig conditions
	skip_hasconfig bool
	files_read     int
	remote_urls    func() []string
}

func new_gitconfig_reader(repo GitRepository, read_file func(string) ([]byte, error), config_files []string) *gitconfig_reader {
	r := &gitconfig_reader{repo: repo, read_file: read_file, config_files: config_files}
	r.remote_urls = sync.OnceValue(r.find_remote_urls)
	return r
}

func (r *gitconfig_reader) find_remote_urls() (ans []string) {
	scanner := &gitconfig_reader{repo: r.repo, read_file: r.read_file, skip_hasconfig: true}
	scanner.callback = func(section, subsection, key, value string) {
		if section == "remote" && subsection != "" && key == "url" {
			ans = append(ans, value)
		}
	}
	files := r.config_files
	if r.repo.CommonDir != "" {
		files = append(slices.Clip(files), r.repo.CommonDir+"/config")
	}
	for _, path := range files {
		scanner.read(path, 0)
	}
	return
}

// read the config file at path and the files it includes
func (r *gitconfig_reader) read(path string, depth int) {
	if depth > max_include_depth || r.files_read >= max_config_files {
		return
	}
	data, err := r.read_file(path)
	if err != nil {
		return // git ignores missing files
	}
	r.files_read++
	parse_gitconfig(utils.UnsafeBytesToString(data), func(section, subsection, key, value string) {
		r.callback(section, subsection, key, value)
		if key != "path" || value == "" {
			return
		}
		if (section == "include" && subsection == "") || (section == "includeif" && r.condition_matches(subsection, path)) {
			// included files are read as if their contents were here
			included := utils.Expanduser(value)
			if !filepath.IsAbs(included) {
				included = dir_with_slash(path) + included
			}
			r.read(included, depth+1)
		}
	})
}

// condition_matches evaluates the condition of an includeIf section in the
// config file at config_path, see man git-config
func (r *gitconfig_reader) condition_matches(condition, config_path string) bool {
	kind, pattern, found := strings.Cut(condition, ":")
	if !found {
		return false
	}
	switch kind {
	case "gitdir", "gitdir/i":
		return r.path_matches(r.repo.GitDir, pattern, config_path, kind == "gitdir/i", true)
	case "worktree", "worktree/i":
		return r.path_matches(r.repo.Worktree, pattern, config_path, kind == "worktree/i", false)
	case "onbranch":
		data, err := r.read_file(r.repo.GitDir + "/HEAD")
		if err != nil {
			return false
		}
		branch, is_branch := strings.CutPrefix(strings.TrimRight(string(data), "\r\n"), "ref: refs/heads/")
		if strings.HasSuffix(pattern, "/") {
			pattern += "**"
		}
		return is_branch && wildmatch("", pattern, branch, false)
	case "hostname":
		hostname, err := os.Hostname()
		return err == nil && wildmatch("", pattern, hostname, false)
	case "hasconfig":
		url_pattern, found := strings.CutPrefix(pattern, "remote.*.url:")
		return found && !r.skip_hasconfig && slices.ContainsFunc(r.remote_urls(), func(url string) bool {
			return wildmatch("", url_pattern, url, false)
		})
	}
	return false
}

// Match a gitdir or worktree condition against path
func (r *gitconfig_reader) path_matches(path, pattern, config_path string, ignore_case, try_unresolved bool) bool {
	if path == "" {
		return false
	}
	prefix := ""
	if strings.HasPrefix(pattern, "~") {
		pattern = utils.Expanduser(pattern)
	}
	if rest, found := strings.CutPrefix(pattern, "./"); found {
		dir, err := filepath.EvalSymlinks(config_path)
		if err != nil {
			dir = config_path
		}
		prefix, pattern = dir_with_slash(dir), rest
	} else if !filepath.IsAbs(pattern) {
		pattern = "**/" + pattern
	}
	if strings.HasSuffix(prefix+pattern, "/") {
		pattern += "**"
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil && wildmatch(prefix, pattern, resolved, ignore_case) {
		return true
	}
	if try_unresolved {
		if absolute, err := filepath.Abs(path); err == nil {
			return wildmatch(prefix, pattern, absolute, ignore_case)
		}
	}
	return false
}

// The value of core.excludesfile for repo, or the default location of the
// global git ignore file. Empty if core.excludesfile is set to the empty string.
func get_global_gitconfig_excludesfile(repo GitRepository, read_file func(string) ([]byte, error), system_gitconfig, home_gitconfig string) (ans string) {
	cfhome := os.Getenv("XDG_CONFIG_HOME")
	if cfhome == "" {
		cfhome = utils.Expanduser("~/.config")
	}
	is_set := false
	files := []string{system_gitconfig, filepath.Join(cfhome, "git", "config"), home_gitconfig}
	r := new_gitconfig_reader(repo, read_file, files)
	r.callback = func(section, subsection, key, value string) {
		if section == "core" && subsection == "" && key == "excludesfile" {
			ans, is_set = value, true
		}
	}
	for _, path := range files {
		r.read(path, 0)
	}
	if !is_set {
		return filepath.Join(cfhome, "git", "ignore")
	}
	return utils.Expanduser(ans)
}

// NewGlobalGitignoreLoader returns a function that gives the global gitignore
// of a repository, which is nil if there is none. Files are read with
// read_file. The returned function is not safe for concurrent use.
func NewGlobalGitignoreLoader(read_file func(path string) ([]byte, error)) func(repo GitRepository) IgnoreFile {
	home_gitconfig := utils.Expanduser("~/.gitconfig")
	cache := map[string]IgnoreFile{}
	return func(repo GitRepository) IgnoreFile {
		path := get_global_gitconfig_excludesfile(repo, read_file, "/etc/gitconfig", home_gitconfig)
		if path == "" {
			return nil
		}
		if !filepath.IsAbs(path) {
			path = strings.TrimSuffix(repo.Worktree, "/") + "/" + path
		}
		ans, found := cache[path]
		if !found {
			if data, err := read_file(path); err == nil {
				q := NewGitignore()
				if q.LoadString(utils.UnsafeBytesToString(data)) == nil {
					ans = q
				}
			}
			cache[path] = ans
		}
		return ans
	}
}
