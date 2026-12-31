// Port of the function name pattern matching from git's xdiff-interface.c.
// This is trivial code that just compiles the patterns, see patterns.go for the actual patterns

package xdiff

import (
	"regexp"
	"strings"
	"sync"
)

type title_pattern struct {
	re     *regexp.Regexp
	negate bool
}

// compile_patterns parses patterns in the syntax of the git
// diff.<driver>.xfuncname setting
func compile_patterns(patterns string, ignore_case bool) TitleFinder {
	compiled := sync.OnceValue(func() (ans []title_pattern) {
		for p := range strings.SplitSeq(patterns, "\n") {
			p, negate := strings.CutPrefix(p, "!")
			if ignore_case {
				p = "(?i)" + p
			}
			re := regexp.MustCompile(p)
			re.Longest() // POSIX regexes find the longest match
			ans = append(ans, title_pattern{re, negate})
		}
		return
	})
	return func(line string) (string, bool) {
		if l, found := strings.CutSuffix(line, "\n"); found {
			line = strings.TrimSuffix(l, "\r")
		}
		for _, p := range compiled() {
			m := p.re.FindStringSubmatchIndex(line)
			if m == nil {
				continue
			}
			if p.negate {
				break
			}
			// the first capture group, if any, is the title
			if len(m) > 3 && m[2] >= 0 {
				return line[m[2]:m[3]], true
			}
			return line[m[0]:m[1]], true
		}
		return "", false
	}
}
