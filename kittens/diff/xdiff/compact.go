// License: LGPL-2.1-or-later
// Copyright (C) 2003 Davide Libenzi <davidel@xmailserver.org>
//
// Port of the change compaction and indent heuristic from xdiff/xdiffi.c.

package xdiff

// git treats only these as whitespace
func is_space(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

const (
	max_indent  = 200
	max_blanks  = 20
	max_sliding = 100

	start_of_file_penalty              = 1
	end_of_file_penalty                = 21
	total_blank_weight                 = -30
	post_blank_weight                  = 6
	relative_indent_penalty            = -4
	relative_indent_with_blank_penalty = 10
	relative_outdent_penalty           = 24
	relative_outdent_with_blank        = 17
	relative_dedent_penalty            = 23
	relative_dedent_with_blank_penalty = 17
	indent_weight                      = 60
)

// get_indent returns -1 for blank lines
func get_indent(line string) int {
	ans := 0
	for i := range len(line) {
		c := line[i]
		if !is_space(c) {
			return ans
		}
		switch c {
		case ' ':
			ans++
		case '\t':
			ans += 8 - ans%8
		}
		if ans >= max_indent {
			return max_indent
		}
	}
	return -1
}

// properties of a hypothetical split of a file above a line
type split_measurement struct {
	end_of_file                    bool
	indent, pre_indent, pre_blank  int
	post_indent, post_blank_length int
}

func measure_split(lines []string, pos int) (m split_measurement) {
	if pos >= len(lines) {
		m.end_of_file = true
		m.indent = -1
	} else {
		m.indent = get_indent(lines[pos])
	}
	m.pre_indent = -1
	for i := pos - 1; i >= 0; i-- {
		if m.pre_indent = get_indent(lines[i]); m.pre_indent != -1 {
			break
		}
		if m.pre_blank++; m.pre_blank == max_blanks {
			m.pre_indent = 0
			break
		}
	}
	m.post_indent = -1
	for i := pos + 1; i < len(lines); i++ {
		if m.post_indent = get_indent(lines[i]); m.post_indent != -1 {
			break
		}
		if m.post_blank_length++; m.post_blank_length == max_blanks {
			m.post_indent = 0
			break
		}
	}
	return
}

// smaller is better for both
type split_score struct{ effective_indent, penalty int }

func (s *split_score) add(m split_measurement) {
	if m.pre_indent == -1 && m.pre_blank == 0 {
		s.penalty += start_of_file_penalty
	}
	if m.end_of_file {
		s.penalty += end_of_file_penalty
	}
	post_blank := 0
	if m.indent == -1 {
		post_blank = 1 + m.post_blank_length
	}
	total_blank := m.pre_blank + post_blank
	s.penalty += total_blank_weight*total_blank + post_blank_weight*post_blank

	indent := m.indent
	if indent == -1 {
		indent = m.post_indent
	}
	any_blanks := total_blank != 0
	s.effective_indent += indent
	pick := func(with_blanks, without int) int {
		if any_blanks {
			return with_blanks
		}
		return without
	}
	switch {
	case indent == -1 || m.pre_indent == -1 || indent == m.pre_indent:
	case indent > m.pre_indent:
		s.penalty += pick(relative_indent_with_blank_penalty, relative_indent_penalty)
	case m.post_indent != -1 && m.post_indent > indent:
		// likely the start of a block
		s.penalty += pick(relative_outdent_with_blank, relative_outdent_penalty)
	default:
		// probably the end of a block
		s.penalty += pick(relative_dedent_with_blank_penalty, relative_dedent_penalty)
	}
}

func (s split_score) is_not_worse_than(o split_score) bool {
	cmp := 0
	if s.effective_indent > o.effective_indent {
		cmp = 1
	} else if s.effective_indent < o.effective_indent {
		cmp = -1
	}
	return indent_weight*cmp+(s.penalty-o.penalty) <= 0
}

// group is a possibly empty run of changed lines, end is the first unchanged
// line after it.
type group struct{ start, end int }

func first_group(f *file) (g group) {
	for f.changed(g.end) {
		g.end++
	}
	return
}

func (g *group) next(f *file) bool {
	if g.end == len(f.ids) {
		return false
	}
	g.start = g.end + 1
	for g.end = g.start; f.changed(g.end); g.end++ {
	}
	return true
}

func (g *group) previous(f *file) bool {
	if g.start == 0 {
		return false
	}
	g.end = g.start - 1
	for g.start = g.end; f.changed(g.start - 1); g.start-- {
	}
	return true
}

// slide_down moves the group towards the end of the file, merging it with any
// group it runs into.
func (g *group) slide_down(f *file) bool {
	if g.end >= len(f.ids) || f.ids[g.start] != f.ids[g.end] {
		return false
	}
	f.set_changed(g.start, false)
	f.set_changed(g.end, true)
	g.start, g.end = g.start+1, g.end+1
	for f.changed(g.end) {
		g.end++
	}
	return true
}

func (g *group) slide_up(f *file) bool {
	if g.start <= 0 || f.ids[g.start-1] != f.ids[g.end-1] {
		return false
	}
	g.start, g.end = g.start-1, g.end-1
	f.set_changed(g.start, true)
	f.set_changed(g.end, false)
	for f.changed(g.start - 1) {
		g.start--
	}
	return true
}

func must(ok bool) {
	if !ok {
		panic("xdiff: the groups of changed lines in the two files are out of sync")
	}
}

// compact slides groups of changes in f, which can often be placed in more than
// one way, to where they are easiest to read. o is the other file.
func (self *differ) compact(f, o *file, algorithm Algorithm) {
	g, go_ := first_group(f), first_group(o)
	for {
		if g.end != g.start {
			self.compact_group(f, o, &g, &go_, algorithm)
		}
		if !g.next(f) {
			break
		}
		must(go_.next(o))
	}
}

func (self *differ) compact_group(f, o *file, g, other *group, algorithm Algorithm) {
	original := *g
	var size, earliest_end, end_matching_other int
	// slide up and then down as far as possible, until nothing more merges
	for {
		size = g.end - g.start
		end_matching_other = -1
		for g.slide_up(f) {
			must(other.previous(o))
		}
		earliest_end = g.end
		if other.end > other.start {
			end_matching_other = g.end
		}
		for g.slide_down(f) {
			must(other.next(o))
			if other.end > other.start {
				end_matching_other = g.end
			}
		}
		if size == g.end-g.start {
			break
		}
	}

	switch {
	case g.end == earliest_end: // no sliding was possible
	case end_matching_other != -1:
		// line up with the changes in the other file
		for other.end == other.start {
			must(g.slide_up(f))
			must(other.previous(o))
		}
	default:
		// use the indent heuristic to choose between the possible positions
		best_shift := -1
		var best split_score
		for shift := max(earliest_end, g.end-size-1, g.end-max_sliding); shift <= g.end; shift++ {
			var score split_score
			score.add(measure_split(f.lines, shift))
			score.add(measure_split(f.lines, shift-size))
			if best_shift == -1 || score.is_not_worse_than(best) {
				best, best_shift = score, shift
			}
		}
		for g.end > best_shift {
			must(g.slide_up(f))
			must(other.previous(o))
		}
	}

	// merged groups can have matching lines that the histogram algorithm can
	// find, so run Myers on them
	if other.end != other.start && algorithm == Histogram && *g != original {
		n, m := g.end-g.start, other.end-other.start
		changed1, changed2 := f.changed_range(g.start, n), o.changed_range(other.start, m)
		clear(changed1)
		clear(changed2)
		self.mark_changes(f.ids[g.start:g.end], o.ids[other.start:other.end], changed1, changed2, Myers)
	}
}
