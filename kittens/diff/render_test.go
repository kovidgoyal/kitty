// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package diff

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kovidgoyal/kitty/tools/tui/graphics"
	"github.com/kovidgoyal/kitty/tools/utils"
)

func TestMessageForAddedFileInNarrowWindow(t *testing.T) {
	use_defaults(t)
	path := write_file(t, t.TempDir(), "added", strings.Repeat("wrapped ", 6)+"\nlast\n")
	lines, err := all_lines(path, 30, 3, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	var message []string
	for _, l := range lines {
		for _, sl := range l.screen_lines {
			message = append(message, sl.left.marked_up_text)
		}
	}
	if !slices.Equal(message[:3], []string{"This file ", "was added", ""}) {
		t.Fatalf("incorrect message: %#v", message)
	}
}

//kitty:race
func TestRenderLargeDiff(t *testing.T) {
	use_defaults(t)
	create_formatters()
	left, right := t.TempDir(), t.TempDir()
	const num_lines = 5000
	write := func(dir, name string, line func(i int) string) {
		text := strings.Builder{}
		for i := range num_lines {
			fmt.Fprintf(&text, "%s line %d\n", line(i), i+1)
		}
		write_file(t, dir, name, text.String())
	}
	same := func(text string) func(int) string { return func(int) string { return text } }
	write(left, "changed", same("old"))
	write(right, "changed", same("new"))
	write(left, "many-hunks", same("same"))
	write(right, "many-hunks", func(i int) string { return utils.IfElse(i%10 == 0, "new", "same") })
	write(left, "one-hunk", same("same"))
	write(right, "one-hunk", func(i int) string { return utils.IfElse(i%3 == 0, "new", "same") })
	write(left, "removed", same("gone"))
	write(right, "added", same("fresh"))
	for i := range 40 {
		write_file(t, right, fmt.Sprintf("small-%02d", i), "text")
	}
	collection, err := create_collection(left, right)
	if err != nil {
		t.Fatal(err)
	}
	var jobs []diff_job
	for _, name := range []string{"changed", "many-hunks", "one-hunk"} {
		jobs = append(jobs, diff_job{filepath.Join(left, name), filepath.Join(right, name)})
	}
	diff_map, err := diff(jobs, 3)
	if err != nil {
		t.Fatal(err)
	}
	// the message about the file being added is wrapped at the narrower width
	for _, columns := range []int{120, 30} {
		lines, err := render(collection, diff_map, screen_size{rows: 25, columns: columns, num_lines: 24}, num_lines, graphics.Size{})
		if err != nil {
			t.Fatal(err)
		}
		if n := len(lines.title_line_indices); n != 45 {
			t.Fatalf("incorrect number of titles: %d", n)
		}
		last_left, last_right, seen, num_hunks, num_complete := 0, 0, 0, 0, 0
		check := func(linenum int, line HalfScreenLine, last *int) {
			if linenum > 0 {
				if linenum != *last+1 || !strings.Contains(line.marked_up_margin_text, fmt.Sprint(linenum)) {
					t.Fatalf("line %d after %d", linenum, *last)
				}
				if *last = linenum; linenum == num_lines {
					num_complete++
				}
			}
		}
		for i := range lines.Len() {
			l := lines.At(i)
			switch l.line_type {
			case TITLE_LINE:
				last_left, last_right = 0, 0
				if idx := lines.title_line_indices[seen]; idx != i {
					t.Fatalf("incorrect title index: %d instead of %d", idx, i)
				}
				seen++
			case HUNK_TITLE_LINE:
				num_hunks++
				last_left, last_right = l.left_reference.linenum-1, l.right_reference.linenum-1
			case CHANGE_LINE, CONTEXT_LINE:
				check(l.left_reference.linenum, l.screen_lines[0].left, &last_left)
				check(l.right_reference.linenum, l.screen_lines[0].right, &last_right)
			}
		}
		if num_hunks != 502 || num_complete != 6 {
			t.Fatalf("incorrect number of hunks: %d or completely shown files: %d", num_hunks, num_complete)
		}
	}
}
