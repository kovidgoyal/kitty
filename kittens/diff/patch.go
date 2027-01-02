// License: GPLv3 Copyright: 2023, Kovid Goyal, <kovid at kovidgoyal.net>

package diff

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"unicode"

	parallel "github.com/kovidgoyal/go-parallel"
	"github.com/kovidgoyal/kitty/kittens/diff/xdiff"
	"github.com/kovidgoyal/kitty/tools/simdstring"
	"github.com/kovidgoyal/kitty/tools/utils"
	"github.com/kovidgoyal/kitty/tools/utils/images"
	"github.com/kovidgoyal/kitty/tools/utils/shlex"
	"github.com/kovidgoyal/kitty/tools/wcswidth"
)

var _ = fmt.Print

// The hunks must be of the files as they are drawn, so ignore the git settings
// that hide or convert text, or leave out the space at the start of empty
// context lines. See also isolated_git_dir.
const GIT_DIFF = `git -c diff.suppressBlankEmpty=false diff --no-color --no-ext-diff --no-textconv --text --exit-code -U_CONTEXT_ --no-index --`
const DIFF_DIFF = `diff -p -U _CONTEXT_ --`

var diff_cmd []string

func set_diff_command(q string) (err error) {
	is_git := false
	isolated_git = nil
	switch q {
	case "auto", "builtin", "":
		diff_cmd = []string{}
	case "diff":
		diff_cmd, _ = shlex.Split(DIFF_DIFF)
	case "git":
		diff_cmd, _ = shlex.Split(GIT_DIFF)
		is_git = true
	default:
		c, err := shlex.Split(q)
		if err != nil {
			return err
		}
		diff_cmd = c
	}
	if is_git {
		isolated_git, err = new_isolated_git_dir(diff_cmd[0])
	}
	return
}

// Region represents a highlighted byte range within a line.
type Region struct{ offset, size int }

// Center holds the highlighted regions for the left (removed) and right (added) sides of a changed line pair.
type Center struct {
	left_regions  []Region
	right_regions []Region
}

type Chunk struct {
	is_context              bool
	left_start, right_start int
	left_count, right_count int
	centers                 []Center
}

func (self *Chunk) add_line() {
	self.right_count++
}

func (self *Chunk) remove_line() {
	self.left_count++
}

func (self *Chunk) context_line() {
	self.left_count++
	self.right_count++
}

// grapheme_boundaries reports for every byte offset in text, including
// len(text), whether a grapheme starts or ends there.
func grapheme_boundaries(text string) []bool {
	ans := make([]bool, len(text)+1)
	ans[0] = true
	pos := 0
	for g := range wcswidth.IteratorOverGraphemes(text) {
		pos += len(g)
		ans[pos] = true
	}
	return ans
}

// common_affixes returns the number of bytes at the start and at the end that
// are the same in a and b. They do not overlap and do not end in the middle of
// a grapheme, as only whole screen cells can be highlighted.
func common_affixes(a, b string) (prefix, suffix int) {
	la, lb := len(a), len(b)
	ml := min(la, lb)
	ga, gb := grapheme_boundaries(a), grapheme_boundaries(b)
	for prefix < ml && a[prefix] == b[prefix] {
		prefix++
	}
	for prefix > 0 && !(ga[prefix] && gb[prefix]) {
		prefix--
	}
	for suffix < ml-prefix && a[la-1-suffix] == b[lb-1-suffix] {
		suffix++
	}
	for suffix > 0 && !(ga[la-suffix] && gb[lb-suffix]) {
		suffix--
	}
	return
}

// changed_center computes the central changed region of left/right at the byte level.
func changed_center(left, right string) (ans Center) {
	if len(left) > 0 && len(right) > 0 {
		ll, rl := len(left), len(right)
		offset, suffix_count := common_affixes(left, right)
		left_size := ll - suffix_count - offset
		right_size := rl - suffix_count - offset
		if left_size > 0 {
			ans.left_regions = []Region{{offset: offset, size: left_size}}
		}
		if right_size > 0 {
			ans.right_regions = []Region{{offset: offset, size: right_size}}
		}
	}
	return
}

var word_regexp = sync.OnceValues(func() (*regexp.Regexp, error) {
	pattern := `\S+`
	if conf != nil && conf.Word_regex != "" {
		pattern = conf.Word_regex
	}
	return regexp.Compile(pattern)
})

// The LCS table in word_diff_center needs one cell per pair of words between
// the first and last changed word, so lines where that span is longer than
// this fall back to changed_center.
const max_word_diff_words = 2048

type word struct {
	text   string
	offset int
	size   int
}

const default_word_regex = `[^\s\p{P}]+`

func words_in(text string, re *regexp.Regexp) (ans []word) {
	if re.String() != default_word_regex {
		for _, m := range re.FindAllStringIndex(text, -1) {
			ans = append(ans, word{text[m[0]:m[1]], m[0], m[1] - m[0]})
		}
		return
	}
	// the same matches as from the regexp, but many times faster
	ans = make([]word, 0, 1+len(text)/4)
	start := -1
	for i, ch := range text {
		if strings.ContainsRune(" \t\n\f\r", ch) || unicode.IsPunct(ch) {
			if start > -1 {
				ans = append(ans, word{text[start:i], start, i - start})
				start = -1
			}
		} else if start < 0 {
			start = i
		}
	}
	if start > -1 {
		ans = append(ans, word{text[start:], start, len(text) - start})
	}
	return
}

// word_diff_center computes highlighted regions for changed words between left and right.
func word_diff_center(left, right string, re *regexp.Regexp) Center {
	left_words, right_words := words_in(left, re), words_in(right, re)
	// Changed words are only highlighted when they pair up by position, which
	// is impossible when the word counts differ, so skip the LCS in that case.
	if len(left_words) != len(right_words) {
		return changed_center(left, right)
	}

	// Strip common prefix and suffix words so LCS only runs on the differing middle.
	prefix := 0
	for prefix < len(left_words) && prefix < len(right_words) && left_words[prefix].text == right_words[prefix].text {
		prefix++
	}
	suffix := 0
	for suffix < len(left_words)-prefix && suffix < len(right_words)-prefix &&
		left_words[len(left_words)-1-suffix].text == right_words[len(right_words)-1-suffix].text {
		suffix++
	}
	lw := left_words[prefix : len(left_words)-suffix]
	rw := right_words[prefix : len(right_words)-suffix]

	m, n := len(lw), len(rw)
	if max(m, n) > max_word_diff_words {
		return changed_center(left, right)
	}
	// LCS dynamic programming table
	dp := make([][]int32, m+1)
	for i := range dp {
		dp[i] = make([]int32, n+1)
	}
	for i := 1; i <= m; i++ {
		for j := 1; j <= n; j++ {
			if lw[i-1].text == rw[j-1].text {
				dp[i][j] = dp[i-1][j-1] + 1
			} else if dp[i-1][j] > dp[i][j-1] {
				dp[i][j] = dp[i-1][j]
			} else {
				dp[i][j] = dp[i][j-1]
			}
		}
	}

	// Backtrack to find changed words within the middle slice.
	left_changed := make([]bool, m)
	right_changed := make([]bool, n)
	i, j := m, n
	for i > 0 && j > 0 {
		if lw[i-1].text == rw[j-1].text {
			i--
			j--
		} else if dp[i-1][j] > dp[i][j-1] {
			left_changed[i-1] = true
			i--
		} else {
			right_changed[j-1] = true
			j--
		}
	}
	for i > 0 {
		left_changed[i-1] = true
		i--
	}
	for j > 0 {
		right_changed[j-1] = true
		j--
	}

	// Remap changed flags to absolute indices within the full words arrays.
	left_changed_abs := make([]bool, len(left_words))
	right_changed_abs := make([]bool, len(right_words))
	for k, c := range left_changed {
		left_changed_abs[prefix+k] = c
	}
	for k, c := range right_changed {
		right_changed_abs[prefix+k] = c
	}

	// Verify that every changed word at index i has a corresponding changed
	// word at the same index i on the other side.  If any position is changed
	// on exactly one side, the lines differ in word count and it makes more
	// sense to highlight the single changed central region of the whole line.
	max_idx := max(len(left_words), len(right_words))
	for idx := range max_idx {
		lc := idx < len(left_words) && left_changed_abs[idx]
		rc := idx < len(right_words) && right_changed_abs[idx]
		if lc != rc {
			return changed_center(left, right)
		}
	}

	// All changed words are positionally paired.  Apply character-level
	// prefix/suffix trimming to each pair so only the differing central bytes
	// are highlighted.
	var ans Center
	for idx := range left_words {
		if !left_changed_abs[idx] {
			continue
		}
		lword := left_words[idx]
		rword := right_words[idx]
		lt := left[lword.offset : lword.offset+lword.size]
		rt := right[rword.offset : rword.offset+rword.size]
		ll, rl := len(lt), len(rt)
		cpfx, csfx := common_affixes(lt, rt)
		lsize := ll - cpfx - csfx
		rsize := rl - cpfx - csfx
		if lsize > 0 {
			ans.left_regions = append(ans.left_regions, Region{offset: lword.offset + cpfx, size: lsize})
		}
		if rsize > 0 {
			ans.right_regions = append(ans.right_regions, Region{offset: rword.offset + cpfx, size: rsize})
		}
	}
	// No words changed, so the change is in the text between them, for
	// example in the whitespace.
	if len(ans.left_regions) == 0 && len(ans.right_regions) == 0 {
		return changed_center(left, right)
	}
	return ans
}

func (self *Chunk) finalize(_ []string, _ []string) {
	// Center computation is performed in parallel by Patch.compute_centers
}

type Hunk struct {
	left_start, left_count     int
	right_start, right_count   int
	title                      string
	added_count, removed_count int
	chunks                     []*Chunk
	current_chunk              *Chunk
	largest_line_number        int
}

func (self *Hunk) new_chunk(is_context bool) *Chunk {
	left_start, right_start := self.left_start, self.right_start
	if len(self.chunks) > 0 {
		c := self.chunks[len(self.chunks)-1]
		left_start = c.left_start + c.left_count
		right_start = c.right_start + c.right_count
	}
	return &Chunk{is_context: is_context, left_start: left_start, right_start: right_start}
}

func (self *Hunk) ensure_diff_chunk() {
	if self.current_chunk == nil || self.current_chunk.is_context {
		if self.current_chunk != nil {
			self.chunks = append(self.chunks, self.current_chunk)
		}
		self.current_chunk = self.new_chunk(false)
	}
}

func (self *Hunk) ensure_context_chunk() {
	if self.current_chunk == nil || !self.current_chunk.is_context {
		if self.current_chunk != nil {
			self.chunks = append(self.chunks, self.current_chunk)
		}
		self.current_chunk = self.new_chunk(true)
	}
}

func (self *Hunk) add_line() {
	self.ensure_diff_chunk()
	self.current_chunk.add_line()
	self.added_count++
}

func (self *Hunk) remove_line() {
	self.ensure_diff_chunk()
	self.current_chunk.remove_line()
	self.removed_count++
}

func (self *Hunk) context_line() {
	self.ensure_context_chunk()
	self.current_chunk.context_line()
}

var err_too_many_lines = errors.New("The diff refers to more lines than are present in the files")

func (self *Hunk) finalize(left_lines, right_lines []string) error {
	if self.current_chunk != nil {
		self.chunks = append(self.chunks, self.current_chunk)
	}
	// Sanity check
	c := self.chunks[len(self.chunks)-1]
	if c.left_start+c.left_count != self.left_start+self.left_count {
		return fmt.Errorf("Left side line mismatch %d != %d", c.left_start+c.left_count, self.left_start+self.left_count)
	}
	if c.right_start+c.right_count != self.right_start+self.right_count {
		return fmt.Errorf("Right side line mismatch %d != %d", c.right_start+c.right_count, self.right_start+self.right_count)
	}
	if (self.left_count > 0 && c.left_start+c.left_count > len(left_lines)) || (self.right_count > 0 && c.right_start+c.right_count > len(right_lines)) {
		return err_too_many_lines
	}
	for _, c := range self.chunks {
		c.finalize(left_lines, right_lines)
	}
	return nil
}

type Patch struct {
	all_hunks                                       []*Hunk
	largest_line_number, added_count, removed_count int
	left_moved_lines, right_moved_lines             *utils.Set[int]
}

func (self *Patch) Len() int { return len(self.all_hunks) }

func splitlines_like_git(raw string, strip_trailing_lines bool, process_line func(string)) {
	sz := len(raw)
	if strip_trailing_lines {
		for sz > 0 && (raw[sz-1] == '\n' || raw[sz-1] == '\r') {
			sz--
		}
	}
	start := 0
	for i := 0; i < sz; i++ {
		// git and diff only end lines at \n, a \r is part of the line
		if raw[i] == '\n' {
			process_line(raw[start:i])
			start = i + 1
		}
	}
	if start < sz {
		process_line(raw[start:sz])
	}
}

func parse_range(x string) (start, count int) {
	s, c, found := strings.Cut(x, ",")
	start, _ = strconv.Atoi(s)
	if start < 0 {
		start = -start
	}
	count = 1
	if found {
		count, _ = strconv.Atoi(c)
	}
	return
}

func parse_hunk_header(line string) *Hunk {
	parts := strings.SplitN(line, "@@", 3)
	linespec := strings.TrimSpace(parts[1])
	title := ""
	if len(parts) == 3 {
		title = strings.TrimSpace(parts[2])
	}
	left, right, _ := strings.Cut(linespec, " ")
	ls, lc := parse_range(left)
	rs, rc := parse_range(right)
	return new_hunk(ls, lc, rs, rc, title)
}

// new_hunk takes the line numbers as they are in a unified diff hunk header
func new_hunk(left_start, left_count, right_start, right_count int, title string) *Hunk {
	return &Hunk{
		title: title, left_start: left_start - 1, left_count: left_count, right_start: right_start - 1, right_count: right_count,
		largest_line_number: utils.Max(left_start-1+left_count, right_start-1+right_count),
	}
}

func (self *Patch) compute_centers(left_lines, right_lines []string) error {
	word_mode := conf != nil && conf.Word_diff_mode == Word_diff_mode_words
	var re *regexp.Regexp
	if word_mode {
		var err error
		re, err = word_regexp()
		if err != nil {
			return fmt.Errorf("Failed to compile word_regex %q: %w", conf.Word_regex, err)
		}
	}

	type pair struct {
		chunk *Chunk
		idx   int
	}
	var pairs []pair
	for _, hunk := range self.all_hunks {
		for _, chunk := range hunk.chunks {
			if !chunk.is_context && chunk.left_count == chunk.right_count {
				for i := 0; i < chunk.left_count; i++ {
					pairs = append(pairs, pair{chunk, i})
				}
			}
		}
	}
	if len(pairs) == 0 {
		return nil
	}
	centers := make([]Center, len(pairs))
	if err := parallel.Run_in_parallel_over_range(0, func(start, end int) {
		for i := start; i < end; i++ {
			p := pairs[i]
			left := left_lines[p.chunk.left_start+p.idx]
			right := right_lines[p.chunk.right_start+p.idx]
			if word_mode {
				centers[i] = word_diff_center(left, right, re)
			} else {
				centers[i] = changed_center(left, right)
			}
		}
	}, 0, len(pairs)); err != nil {
		return err
	}
	ci := 0
	for _, hunk := range self.all_hunks {
		for _, chunk := range hunk.chunks {
			if !chunk.is_context && chunk.left_count == chunk.right_count {
				chunk.centers = centers[ci : ci+chunk.left_count]
				ci += chunk.left_count
			}
		}
	}
	return nil
}

// Use SIMD to efficiently find non-blank lines: a line is non-blank if it
// contains at least one character that is not a space or tab.
func is_non_blank(text string) bool {
	return simdstring.NotIndexByte2String(text, ' ', '\t') >= 0
}

func (self *Patch) detect_moved_lines(left_lines, right_lines []string) {
	// Build maps from line text to lists of line numbers for removed and added lines.
	removed := make(map[string][]int, len(left_lines)) // text -> left line numbers
	added := make(map[string][]int, len(right_lines))  // text -> right line numbers
	for _, hunk := range self.all_hunks {
		for _, chunk := range hunk.chunks {
			if !chunk.is_context {
				for i := 0; i < chunk.left_count; i++ {
					lnum := chunk.left_start + i
					text := left_lines[lnum]
					if is_non_blank(text) {
						removed[text] = append(removed[text], lnum)
					}
				}
				for i := 0; i < chunk.right_count; i++ {
					rnum := chunk.right_start + i
					text := right_lines[rnum]
					if is_non_blank(text) {
						added[text] = append(added[text], rnum)
					}
				}
			}
		}
	}
	// Lines that appear in both removed and added sets are moved lines. When a
	// line appears multiple times on each side, only min(left_count,
	// right_count) occurrences are marked as moved.
	self.left_moved_lines = utils.NewSet[int]()
	self.right_moved_lines = utils.NewSet[int]()
	for text, lnums := range removed {
		if rnums, ok := added[text]; ok {
			count := min(len(lnums), len(rnums))
			for _, lnum := range lnums[:count] {
				self.left_moved_lines.Add(lnum)
			}
			for _, rnum := range rnums[:count] {
				self.right_moved_lines.Add(rnum)
			}
		}
	}
}

func parse_patch(raw string, left_lines, right_lines []string) (ans *Patch, err error) {
	ans = &Patch{all_hunks: make([]*Hunk, 0, 32)}
	var current_hunk *Hunk
	splitlines_like_git(raw, true, func(line string) {
		if strings.HasPrefix(line, "@@ ") {
			current_hunk = parse_hunk_header(line)
			ans.all_hunks = append(ans.all_hunks, current_hunk)
		} else if current_hunk != nil {
			var ch byte
			if len(line) > 0 {
				ch = line[0]
			}
			switch ch {
			case '+':
				current_hunk.add_line()
			case '-':
				current_hunk.remove_line()
			case '\\':
			default:
				current_hunk.context_line()
			}
		}
	})
	err = ans.finalize(left_lines, right_lines)
	return
}

// finalize computes everything that depends on all the hunks being present
func (ans *Patch) finalize(left_lines, right_lines []string) (err error) {
	for _, h := range ans.all_hunks {
		err = h.finalize(left_lines, right_lines)
		if err != nil {
			return
		}
		ans.added_count += h.added_count
		ans.removed_count += h.removed_count
	}
	if len(ans.all_hunks) > 0 {
		ans.largest_line_number = ans.all_hunks[len(ans.all_hunks)-1].largest_line_number
	}
	err = ans.compute_centers(left_lines, right_lines)
	if err == nil && conf.Mark_moved_lines {
		ans.detect_moved_lines(left_lines, right_lines)
	}
	return
}

// run_diff_command returns the output of the external diff command
func run_diff_command(path1, path2 string, num_of_context_lines int) (patch string, err error) {
	context := strconv.Itoa(num_of_context_lines)
	cmd := utils.Map(func(x string) string {
		return strings.ReplaceAll(x, "_CONTEXT_", context)
	}, diff_cmd)

	cmd = append(cmd, path1, path2)
	c := exec.Command(cmd[0], cmd[1:]...)
	if isolated_git != nil {
		isolated_git.apply(c)
	}
	stdout, stderr := bytes.Buffer{}, bytes.Buffer{}
	c.Stdout, c.Stderr = &stdout, &stderr
	if err = c.Run(); err != nil {
		var e *exec.ExitError
		if !errors.As(err, &e) || e.ExitCode() != 1 {
			return "", fmt.Errorf("Failed to diff %s vs. %s with error: %w and output:\n%s", path1, path2, err, stderr.String())
		}
	}
	return stdout.String(), nil
}

func has_lone_cr(data string) bool {
	return strings.Count(data, "\r") != strings.Count(data, "\r\n")
}

func do_diff(file1, file2 string, context_count int) (ans *Patch, err error) {
	// Symlinks that are compared by their targets have no file that can be
	// given to an external command, so use the builtin differ for them.
	_, is_link1 := link_target(file1)
	_, is_link2 := link_target(file2)
	// we resolve symlinks because git diff does not follow symlinks, while diff
	// does. We want consistent behavior, also for integration with git difftool
	// we always want symlinks to be followed.
	path1, path2 := file1, file2
	if !is_link1 {
		if path1, err = filepath.EvalSymlinks(file1); err != nil {
			return
		}
	}
	if !is_link2 {
		if path2, err = filepath.EvalSymlinks(file2); err != nil {
			return
		}
	}
	var lines [2][]string
	if err = for_each_in_parallel(0, 2, func(i int) (err error) {
		lines[i], err = lines_for_path([]string{file1, file2}[i])
		return
	}); err != nil {
		return
	}
	left_lines, right_lines := lines[0], lines[1]
	data1, err := data_for_path(file1)
	if err != nil {
		return
	}
	data2, err := data_for_path(file2)
	if err != nil {
		return
	}
	// the BSD diff program used by macOS also ends lines at a lone \r
	bad_diff_cmd := runtime.GOOS != "linux" && len(diff_cmd) > 0 && filepath.Base(diff_cmd[0]) == "diff" && (has_lone_cr(data1) || has_lone_cr(data2))
	if len(diff_cmd) > 0 && !is_link1 && !is_link2 && !bad_diff_cmd {
		raw, err := run_diff_command(path1, path2, context_count)
		if err != nil {
			return nil, err
		}
		if ans, err = parse_patch(raw, left_lines, right_lines); err != err_too_many_lines {
			return ans, err
		}
	}
	// a symlink target is not text in any language
	var find_title xdiff.TitleFinder
	if !is_link1 && !is_link2 {
		find_title = title_finder_for(file1, file2)
	}
	ans = &Patch{all_hunks: builtin_hunks(data1, data2, context_count, find_title)}
	err = ans.finalize(left_lines, right_lines)
	return
}

type diff_job struct{ file1, file2 string }

func diff(jobs []diff_job, context_count int) (ans map[string]*Patch, err error) {
	ans = make(map[string]*Patch)
	ctx := images.Context{}
	type result struct {
		file1, file2 string
		err          error
		patch        *Patch
	}
	results := make(chan result, len(jobs))
	if err := ctx.SafeParallel(0, len(jobs), func(nums <-chan int) {
		for i := range nums {
			job := jobs[i]
			r := result{file1: job.file1, file2: job.file2}
			r.patch, r.err = do_diff(job.file1, job.file2, context_count)
			results <- r
		}
	}); err != nil {
		panic(err)
	}
	close(results)
	for r := range results {
		if r.err != nil {
			return nil, r.err
		}
		ans[r.file1] = r.patch
	}
	return ans, nil
}
