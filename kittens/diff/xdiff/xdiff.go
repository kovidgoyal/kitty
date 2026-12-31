// License: LGPL-2.1-or-later
// Copyright (C) 2003 Davide Libenzi <davidel@xmailserver.org>
//
// A port to Go of LibXDiff, as used by git (xdiff/xprepare.c, xdiffi.c and
// xemit.c), producing the same changes as git diff does.

// Package xdiff computes line based diffs the way git does.
package xdiff

import (
	"math"
	"strings"
)

type Algorithm int

const (
	Myers Algorithm = iota
	Minimal
	Histogram
)

// Change replaces Count1 lines starting at line Start1 of the first file with
// Count2 lines starting at line Start2 of the second file. Lines are numbered
// from zero.
type Change struct{ Start1, Start2, Count1, Count2 int }

const (
	max_cost_min       = 256
	heuristic_min_cost = 256
	snake_count        = 20
	k_heuristic        = 4
	max_equal_limit    = 1024
	similar_window     = 100
	keep_discard_run   = 4
)

// SplitLines splits text into lines that include their terminating newline.
func SplitLines(text string) []string {
	ans := strings.SplitAfter(text, "\n")
	if ans[len(ans)-1] == "" {
		ans = ans[:len(ans)-1]
	}
	return ans
}

// file is one side of the diff. Lines with the same contents have the same id.
type file struct {
	lines []string
	ids   []int
	// one entry per line with an always false entry at either end
	padded []bool
}

func (self *file) changed(i int) bool { return self.padded[i+1] }

func (self *file) set_changed(i int, val bool) { self.padded[i+1] = val }

func (self *file) changed_range(start, count int) []bool {
	return self.padded[start+1 : start+1+count]
}

type differ struct {
	// scratch space to count the occurrences of every id, on each side
	count1, count2 []int
}

func new_differ(lines1, lines2 []string) (*differ, *file, *file) {
	classes := make(map[string]int, len(lines1))
	classify := func(lines []string) *file {
		f := &file{lines: lines, ids: make([]int, len(lines)), padded: make([]bool, len(lines)+2)}
		for i, line := range lines {
			id, found := classes[line]
			if !found {
				id = len(classes)
				classes[line] = id
			}
			f.ids[i] = id
		}
		return f
	}
	f1, f2 := classify(lines1), classify(lines2)
	return &differ{count1: make([]int, len(classes)), count2: make([]int, len(classes))}, f1, f2
}

// Diff returns the changes that turn lines1 into lines2, in order. The lines
// must include their terminators, as returned by SplitLines.
func Diff(lines1, lines2 []string, algorithm Algorithm) []Change {
	d, f1, f2 := new_differ(lines1, lines2)
	d.mark_changes(f1.ids, f2.ids, f1.changed_range(0, len(lines1)), f2.changed_range(0, len(lines2)), algorithm)
	d.compact(f1, f2, algorithm)
	d.compact(f2, f1, algorithm)

	var ans []Change
	for i, j := 0, 0; i < len(lines1) || j < len(lines2); {
		if !f1.changed(i) && !f2.changed(j) {
			i, j = i+1, j+1
			continue
		}
		c := Change{Start1: i, Start2: j}
		for ; f1.changed(i); i++ {
			c.Count1++
		}
		for ; f2.changed(j); j++ {
			c.Count2++
		}
		ans = append(ans, c)
	}
	return ans
}

// mark_changes sets the entries in changed1 and changed2, which must be all
// false, for the lines that differ.
func (self *differ) mark_changes(ids1, ids2 []int, changed1, changed2 []bool, algorithm Algorithm) {
	if algorithm == Histogram {
		self.histogram(ids1, ids2, changed1, changed2)
		return
	}
	// lines that are the same at the start and at the end need no work
	limit := min(len(ids1), len(ids2))
	start := 0
	for start < limit && ids1[start] == ids2[start] {
		start++
	}
	suffix := 0
	for suffix < limit-start && ids1[len(ids1)-1-suffix] == ids2[len(ids2)-1-suffix] {
		suffix++
	}
	for _, id := range ids1 {
		self.count1[id]++
	}
	for _, id := range ids2 {
		self.count2[id]++
	}
	need_min := algorithm == Minimal
	a := prune(ids1, start, len(ids1)-suffix, self.count2, changed1, need_min)
	b := prune(ids2, start, len(ids2)-suffix, self.count1, changed2, need_min)
	for _, id := range ids1 {
		self.count1[id] = 0
	}
	for _, id := range ids2 {
		self.count2[id] = 0
	}
	num_diagonals := len(a.ids) + len(b.ids) + 3
	m := myers{
		a: a, b: b,
		v:        make([]int, 2*num_diagonals+2),
		forward:  len(b.ids) + 1,
		backward: num_diagonals + len(b.ids) + 1,
		max_cost: max(bogosqrt(num_diagonals), max_cost_min),
	}
	m.compare(0, len(a.ids), 0, len(b.ids), need_min)
}

func bogosqrt(n int) int {
	ans := 1
	for ; n > 0; n >>= 2 {
		ans <<= 1
	}
	return ans
}

// pruned is a file without the lines that are known to be changed
type pruned struct {
	ids     []int
	index   []int // position of every line in the unpruned file
	changed []bool
}

const (
	discard_line = iota
	keep_line
	investigate_line
)

// prune marks the lines that have no match in the other file as changed. Lines
// with very many matches are also discarded, if surrounded by discarded lines.
func prune(ids []int, start, end int, other_count []int, changed []bool, need_min bool) pruned {
	limit := math.MaxInt
	if !need_min {
		limit = min(bogosqrt(len(ids)), max_equal_limit)
	}
	action := make([]uint8, end-start)
	for i := range action {
		switch n := other_count[ids[start+i]]; {
		case n == 0:
			action[i] = discard_line
		case n < limit:
			action[i] = keep_line
		default:
			action[i] = investigate_line
		}
	}
	ans := pruned{ids: make([]int, 0, len(action)), index: make([]int, 0, len(action)), changed: changed}
	for i, a := range action {
		if a == keep_line || (a == investigate_line && !in_discardable_run(action, i)) {
			ans.ids = append(ans.ids, ids[start+i])
			ans.index = append(ans.index, start+i)
		} else {
			changed[start+i] = true
		}
	}
	return ans
}

func in_discardable_run(action []uint8, i int) bool {
	start, end := max(0, i-similar_window), min(len(action)-1, i+similar_window)
	count := func(step int) (discarded, many int) {
		for j := i + step; j >= start && j <= end && action[j] != keep_line; j += step {
			if action[j] == discard_line {
				discarded++
			} else {
				many++
			}
		}
		return
	}
	discarded_before, many_before := count(-1)
	if discarded_before == 0 {
		return false
	}
	discarded_after, many_after := count(1)
	if discarded_after == 0 {
		return false
	}
	discarded := discarded_before + discarded_after
	// each side counts the line itself once
	many := many_before + many_after + 2
	return many*keep_discard_run < many+discarded
}

type myers struct {
	a, b              pruned
	v                 []int
	forward, backward int // offsets of diagonal zero in v
	max_cost          int
}

type split struct {
	i1, i2         int
	min_lo, min_hi bool
}

// split finds a point to divide the box at. See "An O(ND) Difference Algorithm
// and its Variations" by Eugene Myers. The heuristics that give up on finding
// the smallest diff when that is too expensive are those of git.
func (self *myers) split(off1, lim1, off2, lim2 int, need_min bool) split {
	a, b, v, fo, bo := self.a.ids, self.b.ids, self.v, self.forward, self.backward
	dmin, dmax := off1-lim2, lim1-off2
	fmid, bmid := off1-off2, lim1-lim2
	odd := (fmid-bmid)&1 != 0
	fmin, fmax, bmin, bmax := fmid, fmid, bmid, bmid
	v[fo+fmid] = off1
	v[bo+bmid] = lim1

	for cost := 1; ; cost++ {
		got_snake := false
		if fmin > dmin {
			fmin--
			v[fo+fmin-1] = -1
		} else {
			fmin++
		}
		if fmax < dmax {
			fmax++
			v[fo+fmax+1] = -1
		} else {
			fmax--
		}
		for d := fmax; d >= fmin; d -= 2 {
			var i1 int
			if v[fo+d-1] >= v[fo+d+1] {
				i1 = v[fo+d-1] + 1
			} else {
				i1 = v[fo+d+1]
			}
			prev := i1
			i2 := i1 - d
			for i1 < lim1 && i2 < lim2 && a[i1] == b[i2] {
				i1, i2 = i1+1, i2+1
			}
			if i1-prev > snake_count {
				got_snake = true
			}
			v[fo+d] = i1
			if odd && bmin <= d && d <= bmax && v[bo+d] <= i1 {
				return split{i1, i2, true, true}
			}
		}

		if bmin > dmin {
			bmin--
			v[bo+bmin-1] = math.MaxInt
		} else {
			bmin++
		}
		if bmax < dmax {
			bmax++
			v[bo+bmax+1] = math.MaxInt
		} else {
			bmax--
		}
		for d := bmax; d >= bmin; d -= 2 {
			var i1 int
			if v[bo+d-1] < v[bo+d+1] {
				i1 = v[bo+d-1]
			} else {
				i1 = v[bo+d+1] - 1
			}
			prev := i1
			i2 := i1 - d
			for i1 > off1 && i2 > off2 && a[i1-1] == b[i2-1] {
				i1, i2 = i1-1, i2-1
			}
			if prev-i1 > snake_count {
				got_snake = true
			}
			v[bo+d] = i1
			if !odd && fmin <= d && d <= fmax && i1 <= v[fo+d] {
				return split{i1, i2, true, true}
			}
		}

		if need_min {
			continue
		}

		// look for a diagonal that has reached an interesting path
		if got_snake && cost > heuristic_min_cost {
			var ans split
			best := 0
			for d := fmax; d >= fmin; d -= 2 {
				i1 := v[fo+d]
				i2 := i1 - d
				score := (i1 - off1) + (i2 - off2) - abs(d-fmid)
				if score > k_heuristic*cost && score > best &&
					off1+snake_count <= i1 && i1 < lim1 && off2+snake_count <= i2 && i2 < lim2 {
					for k := 1; a[i1-k] == b[i2-k]; k++ {
						if k == snake_count {
							best, ans = score, split{i1: i1, i2: i2, min_lo: true}
							break
						}
					}
				}
			}
			if best > 0 {
				return ans
			}
			for d := bmax; d >= bmin; d -= 2 {
				i1 := v[bo+d]
				i2 := i1 - d
				score := (lim1 - i1) + (lim2 - i2) - abs(d-bmid)
				if score > k_heuristic*cost && score > best &&
					off1 < i1 && i1 <= lim1-snake_count && off2 < i2 && i2 <= lim2-snake_count {
					for k := 0; a[i1+k] == b[i2+k]; k++ {
						if k == snake_count-1 {
							best, ans = score, split{i1: i1, i2: i2, min_hi: true}
							break
						}
					}
				}
			}
			if best > 0 {
				return ans
			}
		}

		// too expensive, split at the furthest reaching path
		if cost >= self.max_cost {
			fbest, fbest1 := -1, -1
			for d := fmax; d >= fmin; d -= 2 {
				i1 := min(v[fo+d], lim1)
				i2 := i1 - d
				if lim2 < i2 {
					i1, i2 = lim2+d, lim2
				}
				if fbest < i1+i2 {
					fbest, fbest1 = i1+i2, i1
				}
			}
			bbest, bbest1 := math.MaxInt, math.MaxInt
			for d := bmax; d >= bmin; d -= 2 {
				i1 := max(off1, v[bo+d])
				i2 := i1 - d
				if i2 < off2 {
					i1, i2 = off2+d, off2
				}
				if i1+i2 < bbest {
					bbest, bbest1 = i1+i2, i1
				}
			}
			if (lim1+lim2)-bbest < fbest-(off1+off2) {
				return split{i1: fbest1, i2: fbest - fbest1, min_lo: true}
			}
			return split{i1: bbest1, i2: bbest - bbest1, min_hi: true}
		}
	}
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// compare recursively divides the box, marking the changed lines
func (self *myers) compare(off1, lim1, off2, lim2 int, need_min bool) {
	a, b := self.a.ids, self.b.ids
	for off1 < lim1 && off2 < lim2 && a[off1] == b[off2] {
		off1, off2 = off1+1, off2+1
	}
	for off1 < lim1 && off2 < lim2 && a[lim1-1] == b[lim2-1] {
		lim1, lim2 = lim1-1, lim2-1
	}
	switch {
	case off1 == lim1:
		for ; off2 < lim2; off2++ {
			self.b.changed[self.b.index[off2]] = true
		}
	case off2 == lim2:
		for ; off1 < lim1; off1++ {
			self.a.changed[self.a.index[off1]] = true
		}
	default:
		s := self.split(off1, lim1, off2, lim2, need_min)
		self.compare(off1, s.i1, off2, s.i2, s.min_lo)
		self.compare(s.i1, lim1, s.i2, lim2, s.min_hi)
	}
}
