package ignorefiles

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

type GitPattern struct {
	line_number int
	only_dirs   bool
	negated     bool
	pattern     string
	parts       []string
	matcher     func(path string) bool
}

type Gitignore struct {
	patterns           []GitPattern
	line_number_offset int
}

func (g Gitignore) Len() int { return len(g.patterns) }

func (g Gitignore) IsIgnored(relpath string, ftype os.FileMode) (is_ignored bool, linenum_of_matching_rule int, pattern string) {
	if os.PathSeparator != '/' {
		relpath = strings.ReplaceAll(relpath, string(os.PathSeparator), "/")
	}
	// the last matching rule wins
	for _, pat := range slices.Backward(g.patterns) {
		if pat.Match(relpath, ftype) {
			return !pat.negated, pat.line_number, pat.pattern
		}
	}
	return false, -1, ""
}

func (g *Gitignore) load_line(line string, line_number int) {
	if p, skipped_line := CompileGitIgnoreLine(line); !skipped_line {
		p.line_number = g.line_number_offset + line_number
		g.patterns = append(g.patterns, p)
	}
}

func (g *Gitignore) LoadLines(lines ...string) error {
	for i, line := range lines {
		g.load_line(line, i)
	}
	g.line_number_offset += len(lines)
	return nil
}

func (g *Gitignore) LoadString(text string) error {
	s := utils.NewLineScanner(text)
	lnum := 0
	for s.Scan() {
		g.load_line(s.Text(), lnum)
		lnum++
	}
	g.line_number_offset += lnum
	return nil
}

func (g *Gitignore) LoadBytes(text []byte) error {
	return g.LoadString(string(text))
}

func (g *Gitignore) LoadPath(path string) error {
	if data, err := os.ReadFile(path); err == nil {
		return g.LoadString(utils.UnsafeBytesToString(data))
	} else {
		return err
	}
}

func (g *Gitignore) LoadFile(f io.Reader) error {
	if data, err := io.ReadAll(f); err == nil {
		return g.LoadString(utils.UnsafeBytesToString(data))
	} else {
		return err
	}
}

func (p GitPattern) Match(path string, ftype fs.FileMode) bool {
	if p.only_dirs && ftype&fs.ModeDir == 0 {
		return false
	}
	return p.matcher(path)
}

// Patterns match only the path itself, not the contents of a directory that
// they name, callers check the parent directories themselves
func anchored_single_match(path string, pattern string) bool {
	matches, err := filepath.Match(pattern, path)
	return err == nil && matches
}

func basename_match(path string, pattern string) bool {
	return anchored_single_match(path[strings.LastIndexByte(path, '/')+1:], pattern)
}

func anchored_simple_match(path string, parts []string) bool {
	for ; path != "" && len(parts) > 0; parts = parts[1:] {
		var name string
		name, path, _ = strings.Cut(path, "/")
		if matches, err := filepath.Match(parts[0], name); err != nil || !matches {
			return false
		}
	}
	return path == "" && len(parts) == 0
}

func anchored_full_match(path string, parts []string) bool {
	for ; len(parts) > 0 && parts[0] != "**"; parts = parts[1:] {
		if path == "" {
			return false
		}
		var name string
		name, path, _ = strings.Cut(path, "/")
		if matches, err := filepath.Match(parts[0], name); err != nil || !matches {
			return false
		}
	}
	if len(parts) == 0 {
		return path == ""
	}
	for len(parts) > 0 && parts[0] == "**" {
		parts = parts[1:]
	}
	if len(parts) == 0 {
		return path != ""
	}
	// ** can match any number of directories, so try what follows it at every level
	for path != "" {
		if anchored_full_match(path, parts) {
			return true
		}
		_, path, _ = strings.Cut(path, "/")
	}
	return false
}

// The POSIX character classes, in the syntax used by filepath.Match(). Like
// git, only ASCII characters are matched.
var posix_character_classes = map[string]string{
	"alnum":  `0-9A-Za-z`,
	"alpha":  `A-Za-z`,
	"blank":  " \t",
	"cntrl":  "\x00-\x1f\x7f",
	"digit":  `0-9`,
	"graph":  `!-~`,
	"lower":  `a-z`,
	"print":  ` -~`,
	"punct":  "!-/:-@[-`{-~",
	"space":  " \t\n\r",
	"upper":  `A-Z`,
	"xdigit": `0-9A-Fa-f`,
}

// Convert the character classes in a gitignore glob to the syntax used by
// filepath.Match(), which negates them only with ^, not !, needs a leading ]
// and any - that is not part of a range to be escaped and does not support
// POSIX classes such as [:alpha:].
func convert_character_classes(glob string) string {
	if !strings.Contains(glob, "[") {
		return glob
	}
	ans := strings.Builder{}
	in_class, can_start_range := false, false
	for i := 0; i < len(glob); i++ {
		ch := glob[i]
		is_range := in_class && ch == '-' && can_start_range && i+1 < len(glob) && glob[i+1] != ']'
		can_start_range = in_class
		switch {
		case ch == '\\' && i+1 < len(glob):
			i++
			ans.WriteByte(ch)
			ans.WriteByte(glob[i])
		case ch == '[' && !in_class:
			in_class = true
			ans.WriteByte(ch)
			if i+1 < len(glob) && (glob[i+1] == '!' || glob[i+1] == '^') {
				i++
				ans.WriteByte('^')
			}
			if i+1 < len(glob) && glob[i+1] == ']' {
				i++
				ans.WriteString(`\]`)
				can_start_range = true
			}
		case ch == ']':
			in_class = false
			ans.WriteByte(ch)
		case is_range:
			i++
			if glob[i] == '\\' && i+1 < len(glob) {
				i++
			}
			_, sz := utf8.DecodeRuneInString(glob[i:])
			ans.WriteString(`-\` + glob[i:i+sz])
			i += sz - 1
			can_start_range = false
		case ch == '-' && in_class:
			ans.WriteString(`\-`)
		case ch == '[' && strings.HasPrefix(glob[i+1:], ":"):
			name, _, _ := strings.Cut(glob[i+2:], "]")
			name, is_posix_class := strings.CutSuffix(name, ":")
			if !is_posix_class {
				ans.WriteByte(ch)
				continue
			}
			chars, found := posix_character_classes[name]
			if !found {
				return "[" // git never matches patterns with unknown classes
			}
			ans.WriteString(chars)
			i += len("[:") + len(name) + len(":]") - 1
			can_start_range = false
		default:
			ans.WriteByte(ch)
		}
	}
	return ans.String()
}

// Parse a line from a .gitignore file, see man gitignore for the syntax
func CompileGitIgnoreLine(line string) (ans GitPattern, skipped_line bool) {
	// Strip comments
	if strings.HasPrefix(line, `#`) {
		skipped_line = true
		return
	}

	// Trim OS-specific carriage returns.
	line = strings.TrimRight(line, "\r")

	// Trim trailing spaces unless backslash escaped
	for strings.HasSuffix(line, " ") {
		if strings.HasSuffix(line, `\ `) {
			line = line[:len(line)-2] + " "
			break
		}
		line = line[:len(line)-1]
	}

	// Empty lines are ignored
	if line == "" {
		skipped_line = true
		return
	}
	ans.pattern = line

	// Handle negated (accept) patterns
	if line[0] == '!' {
		line = line[1:]
		ans.negated = true
	}

	// Handle leading slash used to escape leading # or !
	if strings.HasPrefix(line, `\#`) || strings.HasPrefix(line, `\!`) {
		line = line[1:]
	}
	if strings.HasSuffix(line, "/") {
		ans.only_dirs = true
		line = strings.TrimRight(line, "/")
		if line == "" {
			skipped_line = true
			return
		}
	}
	starts_with_slash := strings.HasPrefix(line, "/")
	if starts_with_slash {
		line = strings.TrimLeft(line, "/")
	}
	ans.parts = strings.Split(line, "/")
	if slices.Contains(ans.parts, "") {
		ans.parts = slices.DeleteFunc(ans.parts, func(x string) bool { return x == "" })
	}
	if len(ans.parts) == 0 {
		skipped_line = true
		return
	}
	for i, part := range ans.parts {
		ans.parts[i] = convert_character_classes(part)
	}
	if len(ans.parts) == 1 {
		pattern := ans.parts[0]
		if pattern == "**" {
			ans.matcher = func(string) bool { return true }
		} else {
			if starts_with_slash {
				ans.matcher = func(path string) bool { return anchored_simple_match(path, []string{pattern}) }
			} else {
				ans.matcher = func(path string) bool { return basename_match(path, pattern) }
			}
		}
	} else {
		if slices.Contains(ans.parts, "**") {
			ans.matcher = func(path string) bool { return anchored_full_match(path, ans.parts) }
		} else {
			ans.matcher = func(path string) bool { return anchored_simple_match(path, ans.parts) }
		}
	}
	return
}

// parse_gitconfig_value removes the quotes, escapes and trailing comment from
// the value of a git config key, see the Syntax section of man git-config
func parse_gitconfig_value(raw string) string {
	raw = strings.TrimSpace(raw)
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
			return ans.String()[:length]
		case !in_quotes && (ch == ' ' || ch == '\t'):
			ans.WriteByte(ch)
			continue
		case ch == '\\' && i+1 < len(raw):
			i++
			switch ch = raw[i]; ch {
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
	return ans.String()[:length]
}

func get_global_gitconfig_excludesfile() (ans string) {
	return _get_global_gitconfig_excludesfile(utils.Expanduser("~/.gitconfig"))
}

func _get_global_gitconfig_excludesfile(home_gitconfig string) (ans string) {
	cfhome := os.Getenv("XDG_CONFIG_HOME")
	if cfhome == "" {
		cfhome = utils.Expanduser("~/.config")
	}
	for _, candidate := range []string{"/etc/gitconfig", filepath.Join(cfhome, "git", "config"), home_gitconfig} {
		if data, err := os.ReadFile(candidate); err == nil {
			s := utils.NewLineScanner(utils.UnsafeBytesToString(data))
			in_core := false
			for s.Scan() {
				line := strings.TrimSpace(s.Text())
				if in_core {
					if strings.HasPrefix(line, "[") {
						in_core = line == "[core]"
						continue
					}
					if k, rest, found := strings.Cut(line, "="); found && strings.ToLower(strings.TrimSpace(k)) == `excludesfile` {
						ans = parse_gitconfig_value(rest)
						ans = utils.Expanduser(ans)
						if !filepath.IsAbs(ans) {
							if a, err := filepath.Abs(ans); err != nil {
								ans = a
							}
						}
					}
				} else if strings.ToLower(line) == "[core]" {
					in_core = true
				}
			}
		}
	}
	if ans == "" {
		ans = filepath.Join(cfhome, "git", "ignore")
	}
	return
}

func get_global_gitignore() (ans IgnoreFile) {
	excludesfile := get_global_gitconfig_excludesfile()
	if data, err := os.ReadFile(excludesfile); err == nil {
		q := NewGitignore()
		if q.LoadString(utils.UnsafeBytesToString(data)) == nil {
			ans = q
		}
	}
	return
}
