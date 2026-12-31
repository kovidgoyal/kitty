// License: BSD-3-Clause
// Copyright (C) 2010, Google Inc. and other copyright owners as documented in
// JGit's IP log. All rights reserved.
//
// Redistribution and use in source and binary forms, with or without
// modification, are permitted provided that the following conditions are met:
//
//   - Redistributions of source code must retain the above copyright notice,
//     this list of conditions and the following disclaimer.
//   - Redistributions in binary form must reproduce the above copyright notice,
//     this list of conditions and the following disclaimer in the
//     documentation and/or other materials provided with the distribution.
//   - Neither the name of the Eclipse Foundation, Inc. nor the names of its
//     contributors may be used to endorse or promote products derived from
//     this software without specific prior written permission.
//
// THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS "AS IS"
// AND ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT LIMITED TO, THE
// IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR A PARTICULAR PURPOSE
// ARE DISCLAIMED. IN NO EVENT SHALL THE COPYRIGHT OWNER OR CONTRIBUTORS BE
// LIABLE FOR ANY DIRECT, INDIRECT, INCIDENTAL, SPECIAL, EXEMPLARY, OR
// CONSEQUENTIAL DAMAGES (INCLUDING, BUT NOT LIMITED TO, PROCUREMENT OF
// SUBSTITUTE GOODS OR SERVICES; LOSS OF USE, DATA, OR PROFITS; OR BUSINESS
// INTERRUPTION) HOWEVER CAUSED AND ON ANY THEORY OF LIABILITY, WHETHER IN
// CONTRACT, STRICT LIABILITY, OR TORT (INCLUDING NEGLIGENCE OR OTHERWISE)
// ARISING IN ANY WAY OUT OF THE USE OF THIS SOFTWARE, EVEN IF ADVISED OF THE
// POSSIBILITY OF SUCH DAMAGE.
//
// Port of xdiff/xhistogram.c.

package xdiff

// lines that occur more often than this are not used as anchors
const max_chain_length = 64

// occurrences of a line in a region of the first file
type occurrences struct{ first, count int }

// all positions here are line numbers starting at one, zero means none
// histogram_index is reused for every region to avoid allocations
type histogram_index struct {
	a, b         []int
	line1, line2 int
	end1, end2   int           // last line of the region
	records      []occurrences // indexed by line id
	line_map     []int         // id of every line, indexed by line - line1
	next         []int         // indexed by line - line1
	max_count    int
	has_common   bool
}

type region struct{ begin1, end1, begin2, end2 int }

func (self *histogram_index) scan() {
	for ptr := self.end1; ptr >= self.line1; ptr-- {
		id := self.a[ptr-1]
		rec := &self.records[id]
		self.next[ptr-self.line1] = rec.first // zero for the first occurrence
		rec.first = ptr
		rec.count++
		self.line_map[ptr-self.line1] = id
	}
}

func (self *histogram_index) try_lcs(lcs *region, b_ptr int) int {
	b_next := b_ptr + 1
	rec := self.records[self.b[b_ptr-1]]
	if rec.count == 0 {
		return b_next
	}
	if rec.count > self.max_count {
		self.has_common = true
		return b_next
	}
	self.has_common = true
	a, b := self.a, self.b
	count_at := func(line int) int { return self.records[self.line_map[line-self.line1]].count }
	as := rec.first
	for {
		np := self.next[as-self.line1]
		bs, ae := b_ptr, as
		be := bs
		rc := rec.count
		for self.line1 < as && self.line2 < bs && a[as-2] == b[bs-2] {
			as, bs = as-1, bs-1
			if 1 < rc {
				rc = min(rc, count_at(as))
			}
		}
		for ae < self.end1 && be < self.end2 && a[ae] == b[be] {
			ae, be = ae+1, be+1
			if 1 < rc {
				rc = min(rc, count_at(ae))
			}
		}
		b_next = max(b_next, be+1)
		if lcs.end1-lcs.begin1 < ae-as || rc < self.max_count {
			*lcs = region{begin1: as, end1: ae, begin2: bs, end2: be}
			self.max_count = rc
		}
		// skip the occurrences inside the match that was just checked
		for np != 0 && np <= ae {
			np = self.next[np-self.line1]
		}
		if np == 0 {
			break
		}
		as = np
	}
	return b_next
}

// find_lcs returns false if all common lines occur too often to be used
func (self *histogram_index) find_lcs(line1, count1, line2, count2 int) (lcs region, ok bool) {
	self.line1, self.line2 = line1, line2
	self.end1, self.end2 = line1+count1-1, line2+count2-1
	self.has_common = false
	self.scan()
	self.max_count = max_chain_length + 1
	for b_ptr := line2; b_ptr <= self.end2; {
		b_ptr = self.try_lcs(&lcs, b_ptr)
	}
	for _, id := range self.a[line1-1 : self.end1] {
		self.records[id] = occurrences{}
	}
	return lcs, !(self.has_common && max_chain_length < self.max_count)
}

func (self *differ) histogram(a, b []int, changed1, changed2 []bool) {
	var recurse func(line1, count1, line2, count2 int)
	index := histogram_index{
		a: a, b: b, records: make([]occurrences, len(self.count1)),
		line_map: make([]int, len(a)), next: make([]int, len(a)),
	}
	mark := func(changed []bool, line, count int) {
		for i := range count {
			changed[line-1+i] = true
		}
	}
	recurse = func(line1, count1, line2, count2 int) {
		for count1 > 0 || count2 > 0 {
			if count1 == 0 {
				mark(changed2, line2, count2)
				return
			}
			if count2 == 0 {
				mark(changed1, line1, count1)
				return
			}
			lcs, ok := index.find_lcs(line1, count1, line2, count2)
			if !ok {
				n, m := line1-1, line2-1
				self.mark_changes(a[n:n+count1], b[m:m+count2], changed1[n:n+count1], changed2[m:m+count2], Myers)
				return
			}
			if lcs.begin1 == 0 && lcs.begin2 == 0 {
				mark(changed1, line1, count1)
				mark(changed2, line2, count2)
				return
			}
			recurse(line1, lcs.begin1-line1, line2, lcs.begin2-line2)
			end1, end2 := line1+count1-1, line2+count2-1
			line1, count1 = lcs.end1+1, end1-lcs.end1
			line2, count2 = lcs.end2+1, end2-lcs.end2
		}
	}
	recurse(1, len(a), 1, len(b))
}
