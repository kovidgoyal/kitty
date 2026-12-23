// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/kovidgoyal/kitty/tools/utils"
)

// Globbing for globinclude. kitty.conf is read by the Python parser, which uses
// pathlib.Path.glob(), so this follows its rules to have the same pattern match
// the same files in kitten config files:
//
//   - Only the pattern is special, never the directory it is relative to
//   - ** matches any number of directories, including none, but does not follow
//     symlinks, as that can loop forever
//   - Other wildcards do follow symlinks
//   - The only wildcards are *, ?, [...] and [!...], braces and backslashes are
//     ordinary characters

// Convert a single path component of a glob pattern to a regular expression,
// with the same syntax as Python's fnmatch module
func component_pattern(pat string) (*regexp.Regexp, error) {
	chars := []rune(pat)
	ans := strings.Builder{}
	ans.WriteString(`(?s)\A`)
	escaped := func(ch rune) string { return fmt.Sprintf(`\x{%x}`, ch) }

	for i := 0; i < len(chars); i++ {
		switch ch := chars[i]; ch {
		case '*':
			ans.WriteString(`.*`)
		case '?':
			ans.WriteString(`.`)
		case '[':
			start := i + 1
			negated := start < len(chars) && chars[start] == '!'
			if negated {
				start++
			}
			end := start + 1 // a ] in the first position is part of the set
			for end < len(chars) && chars[end] != ']' {
				end++
			}
			if end >= len(chars) { // unterminated set, [ is an ordinary character
				ans.WriteString(escaped(ch))
				continue
			}
			set := strings.Builder{}
			for k := start; k < end; k++ {
				if k+2 < end && chars[k+1] == '-' {
					if chars[k] <= chars[k+2] { // reversed ranges match nothing
						set.WriteString(escaped(chars[k]) + "-" + escaped(chars[k+2]))
					}
					k += 2
				} else {
					set.WriteString(escaped(chars[k]))
				}
			}
			switch {
			case set.Len() > 0:
				ans.WriteString("[" + utils.IfElse(negated, "^", "") + set.String() + "]")
			case negated:
				ans.WriteString(`.`)
			default:
				ans.WriteString(`[^\x00-\x{10ffff}]`)
			}
			i = end
		default:
			ans.WriteString(escaped(ch))
		}
	}
	ans.WriteString(`\z`)
	return regexp.Compile(ans.String())
}

// Append to matches the paths that match the components, starting at dir, which
// is either empty or ends with a slash. filepath.Join() is not used as it would
// resolve .. without regard to symlinks. As with pathlib, errors reading
// directories are ignored.
func glob_components(dir string, components []string, matches []string) []string {
	component, rest := components[0], components[1:]
	read_dir := func() []os.DirEntry {
		entries, _ := os.ReadDir(utils.IfElse(dir == "", ".", dir))
		return entries
	}
	is_dir := func(path string) bool {
		s, err := os.Stat(path) // follows symlinks
		return err == nil && s.IsDir()
	}

	if component == "**" {
		for len(rest) > 0 && rest[0] == "**" {
			rest = rest[1:]
		}
		if len(rest) > 0 {
			matches = glob_components(dir, rest, matches)
		}
		for _, e := range read_dir() {
			path := dir + e.Name()
			if e.IsDir() { // false for symlinks
				matches = glob_components(path+"/", components, matches)
			} else if len(rest) == 0 && !is_dir(path) { // a trailing ** matches all files
				matches = append(matches, path)
			}
		}
		return matches
	}

	if !strings.ContainsAny(component, "*?[") {
		path := dir + component
		if len(rest) > 0 {
			return glob_components(path+"/", rest, matches)
		}
		if _, err := os.Lstat(path); err == nil {
			matches = append(matches, path)
		}
		return matches
	}

	pat, err := component_pattern(component)
	if err != nil {
		return matches
	}
	for _, e := range read_dir() {
		if !pat.MatchString(e.Name()) {
			continue
		}
		path := dir + e.Name()
		if len(rest) == 0 {
			matches = append(matches, path)
		} else if is_dir(path) {
			matches = glob_components(path+"/", rest, matches)
		}
	}
	return matches
}

// Return the paths matching pattern, which is relative to base_dir unless it is
// absolute, sorted by path components, the same as sorted() in Python.
func glob_include(base_dir, pattern string) []string {
	// a trailing slash matches only directories, which cannot be included
	if strings.HasSuffix(pattern, "/") {
		return nil
	}
	if filepath.IsAbs(pattern) {
		base_dir = "/"
	}
	components := slices.DeleteFunc(strings.Split(pattern, "/"), func(x string) bool { return x == "" || x == "." })
	if len(components) == 0 {
		return nil
	}
	if base_dir != "" && !strings.HasSuffix(base_dir, "/") {
		base_dir += "/"
	}
	matches := glob_components(base_dir, components, nil)
	slices.SortFunc(matches, func(a, b string) int {
		return slices.Compare(strings.Split(a, "/"), strings.Split(b, "/"))
	})
	return slices.Compact(matches)
}
