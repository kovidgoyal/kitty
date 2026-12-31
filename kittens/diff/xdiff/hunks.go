// License: LGPL-2.1-or-later
// Copyright (C) 2003 Davide Libenzi <davidel@xmailserver.org>
//
// Port of the grouping of changes into hunks from xdiff/xemit.c.

package xdiff

import (
	"strings"
	"unicode/utf8"
)

// git truncates function names to this many bytes
const max_title_size = 80

// TitleFinder returns the text to show in a hunk header for line, if line is
// one that starts a function or similar.
type TitleFinder func(line string) (string, bool)

// default_title is git's rule for lines that start a function
func default_title(line string) (string, bool) {
	if line == "" {
		return "", false
	}
	if c := line[0]; c == '_' || c == '$' || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') {
		return line, true
	}
	return "", false
}

// Hunk is a group of nearby changes along with the lines of context around
// them. The line numbers are those of a unified diff hunk header: they start
// at one, except that for a side with no lines it is the number of the line
// before the hunk.
type Hunk struct {
	Start1, Count1, Start2, Count2 int
	Title                          string
	Changes                        []Change
}

func truncate_title(x string) string {
	if len(x) > max_title_size {
		n := max_title_size
		for n > 0 && !utf8.RuneStart(x[n]) {
			n--
		}
		x = x[:n]
	}
	return strings.TrimRight(x, " \t\r\n")
}

// MakeHunks groups changes, as returned by Diff, into hunks. The title of a
// hunk is the closest line before it that find_title accepts.
func MakeHunks(changes []Change, lines1, lines2 []string, context int, find_title TitleFinder) []Hunk {
	if find_title == nil {
		find_title = default_title
	}
	var ans []Hunk
	title := ""
	searched_up_to := -1
	for len(changes) > 0 {
		n := 1
		for n < len(changes) && changes[n].Start1-(changes[n-1].Start1+changes[n-1].Count1) <= 2*context {
			n++
		}
		first, last := changes[0], changes[n-1]
		s1, s2 := max(first.Start1-context, 0), max(first.Start2-context, 0)
		end1, end2 := last.Start1+last.Count1, last.Start2+last.Count2
		trailing := min(context, len(lines1)-end1, len(lines2)-end2)
		h := Hunk{Start1: s1, Count1: end1 + trailing - s1, Start2: s2, Count2: end2 + trailing - s2, Changes: changes[:n]}
		if h.Count1 > 0 {
			h.Start1++
		}
		if h.Count2 > 0 {
			h.Start2++
		}
		// lines already searched for an earlier hunk are not searched again,
		// its title is kept when nothing new is found
		for i := min(s1, len(lines1)) - 1; i > searched_up_to; i-- {
			if t, found := find_title(lines1[i]); found {
				title = truncate_title(t)
				break
			}
		}
		searched_up_to = s1 - 1
		h.Title = title
		ans = append(ans, h)
		changes = changes[n:]
	}
	return ans
}
