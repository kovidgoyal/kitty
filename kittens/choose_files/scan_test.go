package choose_files

import (
	"fmt"
	"io/fs"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/kovidgoyal/kitty/tools/fzf"
	"github.com/kovidgoyal/kitty/tools/ignorefiles"
	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

func TestAsLower(t *testing.T) {
	buf := [512]byte{}
	for _, q := range []string{
		"abc", "aBc", "aBCCf83Dx", "mOoseÇa", "89ÇĞxxA", "", "23", "aIİBc",
	} {
		n := as_lower(q, buf[:])
		actual := utils.UnsafeBytesToString(buf[:n])
		if diff := cmp.Diff(strings.ToLower(q), actual); diff != "" {
			t.Fatalf("Failed to lowercase: %#v\n%s", q, diff)
		}
	}
}

type node struct {
	name     string
	children map[string]*node
	data     string
}

func (n node) Name() string {
	return n.name
}

func (n node) IsDir() bool {
	return n.children != nil
}

func (n node) String() string {
	return fmt.Sprintf("{name: %s num_children: %d}", n.name, len(n.children))
}

func (n node) Type() fs.FileMode {
	if n.children == nil {
		return 0
	}
	return fs.ModeDir
}

func (n node) Info() (fs.FileInfo, error) {
	return nil, fmt.Errorf("Info() not implemented")
}

func random_name(r *rand.Rand) string {
	length := 3 + r.Intn(23)
	bytes := make([]byte, length)
	for i := range length {
		bytes[i] = byte(r.Intn(26) + 'a')
	}
	return string(bytes)
}

func (n *node) generate_random_tree(depth, breadth int) {
	r := rand.New(rand.NewSource(111))
	n.children = make(map[string]*node)
	for range breadth {
		c := &node{name: random_name(r)}
		n.children[c.name] = c
		if depth > 0 && r.Intn(10) < 3 {
			c.generate_random_tree(depth-1, breadth)
		}
	}
}

func (n node) dir_entries() []fs.DirEntry {
	entries := make([]fs.DirEntry, 0, len(n.children))
	for _, v := range n.children {
		entries = append(entries, v)
	}
	return entries
}

func (n node) ReadFile(name string) ([]byte, error) {
	if name == string(os.PathSeparator) {
		return nil, fs.ErrNotExist
	}
	p := &n
	for x := range strings.SplitSeq(strings.Trim(filepath.Clean(name), string(os.PathSeparator)), string(os.PathSeparator)) {
		c, found := p.children[x]
		if !found {
			return nil, fs.ErrNotExist
		}
		p = c
	}
	return []byte(p.data), nil
}

func (n node) ReadDir(name string) ([]fs.DirEntry, error) {
	if name == string(os.PathSeparator) {
		return n.dir_entries(), nil
	}
	p := &n
	for x := range strings.SplitSeq(strings.Trim(name, string(os.PathSeparator)), string(os.PathSeparator)) {
		c, found := p.children[x]
		if !found {
			return nil, fs.ErrNotExist
		}
		if !c.IsDir() {
			return nil, fs.ErrExist
		}
		p = c
	}
	return p.dir_entries(), nil
}

//kitty:race
func TestChooseFilesIgnore(t *testing.T) {
	root := node{name: string(os.PathSeparator), children: map[string]*node{
		"a":          {name: "a"},
		"b":          {name: "b"},
		"c.png":      {name: "c.png"},
		".ignore":    {name: ".ignore", data: "a\nx/s/n"},
		".gitignore": {name: ".gitignore", data: "b"},
		"x": {name: "x", children: map[string]*node{
			"1": {name: "1"}, "2": {name: "2"}, "3": {name: "3"},
			"s": {name: "s", children: map[string]*node{
				"m": {name: "m"}, "n": {name: "n"},
			}},
		}},
		"y": {name: "y", children: map[string]*node{
			"3": {name: "3"}, "4": {name: "4"}, "5": {name: "5"},
			"s": {name: "s", children: map[string]*node{
				"3": {name: "3"}, "4": {name: "4"}, "5": {name: "5"}, "6": {name: "6"},
			}},
			".gitignore": {name: ".gitignore", data: "/s/5"},
			".git": {name: ".git", children: map[string]*node{
				"info": {name: "info", children: map[string]*node{
					"exclude": {name: "exclude", data: "s/4"},
				}},
			}},
		}},
		"z": {name: "z", children: map[string]*node{
			"5": {name: "5"}, "6": {name: "6"}, "7.png": {name: "7.png"},
			"d":          {name: "d", children: map[string]*node{}},
			".gitignore": {name: ".gitignore", data: "5\nd"},
			".git":       {name: ".git", data: "gitdir: /elsewhere"},
		}},
	}}
	scan := func(respect_ignores bool, filter func(string) bool, expected string) {
		ch := make(chan bool)
		s := new_filesystem_scanner("/", ch, filter)
		s.dir_reader = root.ReadDir
		s.file_reader = root.ReadFile
		s.global_gitignore = ignorefiles.NewGitignore()
		s.global_ignore = ignorefiles.NewGitignore()
		s.respect_ignores = respect_ignores
		if err := s.global_gitignore.LoadLines("*.png", "s/3"); err != nil {
			t.Fatal(err)
		}
		if err := s.global_ignore.LoadLines("x/3"); err != nil {
			t.Fatal(err)
		}
		s.Start()
		for range ch {
		}
		if s.err != nil {
			t.Fatal(s.err)
		}
		ci := CollectionIndex{}
		actual := utils.Map(func(x ResultItem) string { return x.text }, s.Batch(&ci))
		if diff := cmp.Diff(strings.Split(expected, ` `), actual); diff != "" {
			t.Fatalf("Incorrect ignoring:\n%s", diff)
		}
	}
	r := func(respect_ignores bool, expected string) { scan(respect_ignores, nil, expected) }
	r(true, `x y z b c.png x/s x/1 x/2 y/s y/3 y/4 y/5 z/6 x/s/m y/s/6`)
	r(false, `x y z a b c.png x/s x/1 x/2 x/3 y/s y/3 y/4 y/5 z/d z/5 z/6 z/7.png x/s/m x/s/n y/s/3 y/s/4 y/s/5 y/s/6`)
	// in directories only mode files are filtered out, but .git files must still be noticed
	dirs_only := func(string) bool { return false }
	scan(true, dirs_only, `x y z x/s y/s`)
	scan(false, dirs_only, `x y z x/s y/s z/d`)
}

// The global gitignore is determined for each repository
//
//kitty:race
func TestChooseFilesPerRepositoryGlobalGitignore(t *testing.T) {
	root := tree_from_files(map[string]string{
		"a/.git/x": "", "a/one": "", "a/sub/one": "", "a/two": "",
		"b/.git": "gitdir: /store/b", "b/one": "", "b/two": "",
		"c/one": "", "c/two": "",
		"store/b/commondir": "../common",
	})
	ch := make(chan bool)
	s := new_filesystem_scanner("/", ch, nil)
	s.dir_reader = root.ReadDir
	s.file_reader = root.ReadFile
	var repos []ignorefiles.GitRepository
	s.global_gitignore_for = func(repo ignorefiles.GitRepository) ignorefiles.IgnoreFile {
		repos = append(repos, repo)
		ans := ignorefiles.NewGitignore()
		if err := ans.LoadLines(utils.IfElse(repo.Worktree == "/a", "one", "two")); err != nil {
			t.Error(err)
		}
		return ans
	}
	s.Start()
	for range ch {
	}
	if s.err != nil {
		t.Fatal(s.err)
	}
	if diff := cmp.Diff([]ignorefiles.GitRepository{
		{Worktree: "/a", GitDir: "/a/.git", CommonDir: "/a/.git"},
		{Worktree: "/b", GitDir: "/store/b", CommonDir: "/store/b/../common"},
	}, repos); diff != "" {
		t.Fatalf("Incorrect repositories:\n%s", diff)
	}
	ci := CollectionIndex{}
	actual := utils.Map(func(x ResultItem) string { return x.text }, s.Batch(&ci))
	expected := `a b c store a/sub a/two b/one c/one c/two store/b store/b/commondir`
	if diff := cmp.Diff(strings.Split(expected, ` `), actual); diff != "" {
		t.Fatalf("Incorrect ignoring:\n%s", diff)
	}
}

// build a tree from a map of file paths to file contents
func tree_from_files(files map[string]string) node {
	root := node{name: string(os.PathSeparator), children: map[string]*node{}}
	for path, data := range files {
		p := &root
		for part := range strings.SplitSeq(path, "/") {
			if p.children == nil {
				p.children = map[string]*node{}
			}
			if p.children[part] == nil {
				p.children[part] = &node{name: part}
			}
			p = p.children[part]
		}
		p.data = data
	}
	return root
}

//kitty:race
func TestChooseFilesGitRepos(t *testing.T) {
	root := tree_from_files(map[string]string{
		// a repository with a submodule
		"r/.git/info/exclude":            "x",
		"r/.git/modules/sm/info/exclude": "y",
		"r/.git/worktrees/w/commondir":   "../..\n",
		"r/sm/.git":                      "gitdir: ../.git/modules/sm\n",
		"r/sm/x":                         "",
		"r/sm/y":                         "",
		"r/sm/z":                         "",
		"r/x":                            "",
		"r/.gitignore":                   "q",
		"r/.ignore":                      "i",
		"r/q":                            "",
		"r/sm/q":                         "",
		"r/sm/i":                         "",
		// .gitignore files in sub directories of a repository
		"r/s/.gitignore": "n\n/a",
		"r/s/a":          "",
		"r/s/n":          "",
		"r/s/t/a":        "",
		"r/s/t/n":        "",
		// negations override the rules of parent directories
		"n/.git/info/exclude": "",
		"n/.gitignore":        "build\n*.log",
		"n/s/.gitignore":      "!build/\n!k.log",
		"n/s/build/f":         "",
		"n/s/k.log":           "",
		"n/s/o.log":           "",
		// which are not used outside of repositories
		"p/.gitignore": "n",
		"p/n":          "",
		// a worktree of that repository
		"w/.git": "gitdir: /r/.git/worktrees/w\n",
		"w/x":    "",
		"w/y":    "",
	})
	ch := make(chan bool)
	s := new_filesystem_scanner("/", ch, nil)
	s.dir_reader = root.ReadDir
	s.file_reader = root.ReadFile
	s.Start()
	for range ch {
	}
	if s.err != nil {
		t.Fatal(s.err)
	}
	actual := utils.Map(func(x ResultItem) string { return x.text }, s.Batch(&CollectionIndex{}))
	// batches are in breadth first order with the entries of each directory sorted
	if diff := cmp.Diff(strings.Split(`n p r w n/s p/n r/s r/sm w/y n/s/build n/s/k.log r/s/t r/sm/q r/sm/x r/sm/z n/s/build/f r/s/t/a`, ` `), actual); diff != "" {
		t.Fatalf("Incorrect ignoring:\n%s", diff)
	}
}

//kitty:race
func TestChooseFilesMaxDepth(t *testing.T) {
	root := node{name: string(os.PathSeparator), children: map[string]*node{
		"a": {name: "a"},
		"x": {name: "x", children: map[string]*node{
			"1": {name: "1"},
			"s": {name: "s", children: map[string]*node{"m": {name: "m"}}},
		}},
		"y": {name: "y", children: map[string]*node{"2": {name: "2"}}},
	}}
	r := func(max_depth uint64, expected string, expected_dirs ...string) {
		ch := make(chan bool)
		s := new_filesystem_scanner("/", ch, nil)
		s.max_depth = max_depth
		var dirs []string
		s.dir_reader = func(path string) ([]fs.DirEntry, error) {
			dirs = append(dirs, path)
			return root.ReadDir(path)
		}
		s.file_reader = root.ReadFile
		s.Start()
		for range ch {
		}
		if s.err != nil {
			t.Fatal(s.err)
		}
		ci := CollectionIndex{}
		actual := utils.Map(func(x ResultItem) string { return x.text }, s.Batch(&ci))
		if diff := cmp.Diff(strings.Split(expected, ` `), actual); diff != "" {
			t.Fatalf("Incorrect entries at max_depth=%d:\n%s", max_depth, diff)
		}
		if diff := cmp.Diff(expected_dirs, dirs); diff != "" {
			t.Fatalf("Incorrect directories scanned at max_depth=%d:\n%s", max_depth, diff)
		}
	}
	all := `x y a x/s x/1 y/2 x/s/m`
	all_dirs := []string{"/", "/x/", "/y/", "/x/s/"}
	r(1, `x y a`, "/")
	r(2, `x y a x/s x/1 y/2`, "/", "/x/", "/y/")
	r(3, all, all_dirs...)
	r(4, all, all_dirs...)
	r(0, all, all_dirs...)
}

//kitty:race
func TestChooseFilesScoring(t *testing.T) {
	root := node{name: string(os.PathSeparator), children: map[string]*node{
		"b":     {name: "b"},
		"a":     {name: "a"},
		"c.png": {name: "c.png"},
		"x": {name: "x", children: map[string]*node{
			"1": {name: "1"}, "2": {name: "2"}, "3": {name: "3"},
			"s": {name: "s", children: map[string]*node{
				"m": {name: "m"}, "n": {name: "n"},
			}},
		}},
		"y": {name: "y", children: map[string]*node{
			"3": {name: "3"}, "4": {name: "4"}, "5": {name: "5"},
		}},
	}}
	wg := sync.WaitGroup{}
	wg.Add(1)
	s := NewFileSystemScorer(string(os.PathSeparator), "", Filter{}, false, func(err error, is_complete bool) {
		if is_complete {
			wg.Done()
		}
	})
	s.dir_reader = root.ReadDir
	s.global_gitignore = ignorefiles.NewGitignore()
	s.Start()
	wg.Wait()
	results := func() (ans []string) {
		rr, _ := s.Results()
		for _, r := range rr.RenderedMatches(CollectionIndex{}, -1) {
			ans = append(ans, r.text)
		}
		return
	}
	ae := func(query string, expected ...string) {
		wg.Add(1)
		s.Change_query(query)
		wg.Wait()
		if diff := cmp.Diff(expected, results()); diff != "" {
			t.Fatalf("Query less scoring failed\n%s", diff)
		}
	}
	ae("a", "a")
	ae("3", "x/3", "y/3")
	ae("s", "x/s", "x/s/m", "x/s/n")
	ae("sn", "x/s/n")
	ae("", "x", "y", "a", "b", "c.png", "x/s", "x/1", "x/2", "x/3", "y/3", "y/4", "y/5", "x/s/m", "x/s/n")

	af := func(filter string, expected ...string) {
		f, _ := NewFilter(filter)
		wg.Add(1)
		s.Change_filter(*f)
		wg.Wait()
		if diff := cmp.Diff(expected, results()); diff != "" {
			t.Fatalf("filter %s failed\n%s", filter, diff)
		}
	}
	af("glob:a:A", "x", "y", "a", "x/s")
	af("glob:[ab]:A", "x", "y", "a", "b", "x/s")
	af("mime:image/png:A", "x", "y", "c.png", "x/s")
	af("mime:image/*:A", "x", "y", "c.png", "x/s")
	af("glob:*:All", "x", "y", "a", "b", "c.png", "x/s", "x/1", "x/2", "x/3", "y/3", "y/4", "y/5", "x/s/m", "x/s/n")
}

//kitty:race
func TestChooseFilesChangingQueries(t *testing.T) {
	root := node{name: string(os.PathSeparator)}
	root.generate_random_tree(3, 30)
	done := make(chan bool, 1)
	s := NewFileSystemScorer("/", "", Filter{}, false, func(err error, is_complete bool) {
		if err != nil {
			t.Error(err)
		}
		if is_complete {
			done <- true
		}
	})
	scan_allowed := make(chan bool)
	s.dir_reader = func(path string) ([]fs.DirEntry, error) {
		if path != "/" {
			<-scan_allowed
		}
		return root.ReadDir(path)
	}
	s.file_reader = root.ReadFile
	s.global_gitignore = ignorefiles.NewGitignore()
	s.Start()
	// changing the query while scanning must not stop the scan
	s.Change_query("x")
	s.Change_query("a")
	close(scan_allowed)
	matcher := fzf.NewFuzzyMatcher(fzf.PATH_SCHEME)
	check := func(query string) {
		t.Helper()
		<-done
		var all []ResultItem
		for ci := (CollectionIndex{}); ; {
			b := s.scanner.Batch(&ci)
			if len(b) == 0 {
				break
			}
			all = append(all, b...)
		}
		if len(all) < 10000 {
			t.Fatalf("the scan was stopped with only %d items", len(all))
		}
		scores, err := matcher.Score(utils.Map(func(r ResultItem) string { return r.text }, all), query)
		if err != nil {
			t.Fatal(err)
		}
		type result struct {
			Text      string
			Positions []int
			Score     uint
			Idx       int
		}
		var expected []result
		for i, r := range scores {
			if query == "" || r.Score > 0 {
				expected = append(expected, result{all[i].text, r.Positions, r.Score, i})
			}
		}
		slices.SortStableFunc(expected, func(a, b result) int {
			if a.Score != b.Score {
				return int(b.Score) - int(a.Score)
			}
			return utils.IfElse(query == "", 0, len(a.Text)-len(b.Text))
		})
		results, is_complete := s.Results()
		if !is_complete || results.Len() != len(expected) {
			t.Fatalf("got %d results instead of %d for %#v", results.Len(), len(expected), query)
		}
		for i, r := range results.RenderedMatches(CollectionIndex{}, -1) {
			if e := expected[i]; r.text != e.Text || !slices.Equal(r.positions, e.Positions) || int(r.score.Index()) != e.Idx {
				t.Fatalf("incorrect result at %d for %#v: %s != %v", i, query, r, e)
			}
		}
	}
	check("a")
	for _, q := range []string{"ab", "abc", "ab", "abcd", "a", "", "z", "zé", "b/c", "qqqqqqqq", "q"} {
		s.Change_query(q)
		check(q)
	}
}

// TestChooseFilesQueryDuringSlowScan checks that a new query is applied to what
// has been scanned without waiting for the scan to find more.
//
//kitty:race
func TestChooseFilesQueryDuringSlowScan(t *testing.T) {
	root := node{name: string(os.PathSeparator), children: map[string]*node{
		"abc": {name: "abc"}, "dir": {name: "dir", children: map[string]*node{}},
	}}
	updated := make(chan bool, 1)
	s := NewFileSystemScorer("/", "", Filter{}, false, func(err error, is_complete bool) {
		if err != nil {
			t.Error(err)
		}
		select {
		case updated <- true:
		default:
		}
	})
	scan_allowed := make(chan bool)
	defer close(scan_allowed)
	s.dir_reader = func(path string) ([]fs.DirEntry, error) {
		if path != "/" {
			<-scan_allowed
		}
		return root.ReadDir(path)
	}
	s.file_reader = root.ReadFile
	s.global_gitignore = ignorefiles.NewGitignore()
	s.Start()
	defer s.Cancel()
	wait_for := func(num int) {
		t.Helper()
		timeout := time.After(5 * time.Second)
		for {
			if r, _ := s.Results(); r.Len() == num {
				return
			}
			select {
			case <-updated:
			case <-timeout:
				t.Fatalf("did not get %d results", num)
			}
		}
	}
	wait_for(2)
	s.Change_query("a")
	wait_for(1)
}

func combined_filter(t *testing.T, specs ...string) Filter {
	t.Helper()
	filters := make([]Filter, 0, len(specs))
	for _, spec := range specs {
		f, err := NewFilter(spec)
		if err != nil {
			t.Fatal(err)
		}
		filters = append(filters, *f)
	}
	return CombinedFilter(filters...)
}

func TestChooseFilesFilterEquality(t *testing.T) {
	f := func(specs ...string) Filter { return combined_filter(t, specs...) }
	for _, tc := range []struct {
		a, b  Filter
		equal bool
	}{
		{f("glob:*.txt:A"), f("glob:*.txt:B"), true},
		{f("glob:*.txt:A"), f("mime:*.txt:A"), false},
		{f("glob:*.txt:A", "glob:*.jpg:A"), f("glob:*.jpg:B", "glob:*.txt:B"), true},
		{f("glob:*.txt:A", "glob:*.jpg:A"), f("glob:*.txt:A", "glob:*.png:A"), false},
		{f("glob:*.txt:A", "glob:*.jpg:A"), f("glob:*.txt:A"), false},
		{f("glob:*.txt:A", "glob:*.txt:A"), f("glob:*.txt:A"), true},
		{f("mime:image/*:A", "glob:*.mkv:A"), f("mime:image/*:A", "mime:*.mkv:A"), false},
		{f("glob:*.txt:A", "glob:*.jpg:A"), CombinedFilter(f("glob:*.jpg:A"), f("glob:*.txt:A", "glob:*.jpg:A")), true},
		{f("glob:*:A"), Filter{}, true},
		{f("glob:*:A"), f("glob:*.txt:A"), false},
	} {
		if tc.a.Equal(tc.b) != tc.equal || tc.b.Equal(tc.a) != tc.equal {
			t.Errorf("expected Equal(%s, %s) to be %v", tc.a, tc.b, tc.equal)
		}
	}
	if s := f("glob:*.txt:A", "mime:image/*:A").String(); s != "glob:*.txt:A, mime:image/*:A" {
		t.Errorf("unexpected string representation of combined filter: %s", s)
	}
}

//kitty:race
func TestChooseFilesCombinedFilters(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"a.txt", "b.jpg", "c.png"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	first := combined_filter(t, "glob:*.txt:First", "glob:*.jpg:First")
	second := combined_filter(t, "glob:*.txt:Second", "glob:*.png:Second")
	var scan_err error
	s := NewFileSystemScorer(root, "", first, false, func(err error, complete bool) {
		if err != nil {
			scan_err = err
		}
	})
	h := Handler{state: State{
		current_dir: root, current_filter: "First", filter_map: map[string]Filter{"First": first, "Second": second},
	}}
	h.result_manager = &ResultManager{settings: &h.state, scorer: s}
	check := func(expected ...string) {
		t.Helper()
		s.current_worker_wait.Wait()
		if scan_err != nil {
			t.Fatal(scan_err)
		}
		results, _ := s.Results()
		var actual []string
		for _, item := range results.RenderedMatches(CollectionIndex{}, -1) {
			actual = append(actual, item.text)
		}
		slices.Sort(actual)
		if diff := cmp.Diff(expected, actual); diff != "" {
			t.Fatalf("incorrect results for filter %s:\n%s", h.state.current_filter, diff)
		}
	}
	s.Start()
	check("a.txt", "b.jpg")
	h.set_filter("Second")
	check("a.txt", "c.png")
	h.set_filter("First")
	check("a.txt", "b.jpg")
}

//kitty:race
func TestChooseFilesDirectorySymlinks(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "real-dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"file.txt", "real-dir/nested.txt"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, target := range map[string]string{"linked-dir": "real-dir", "linked-file.txt": "file.txt"} {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	filter, err := NewFilter("glob:*.txt:Text files")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name           string
		mode           Mode
		filter         Filter
		want, selected []string
	}{
		{"directories", SELECT_SINGLE_DIR, Filter{},
			[]string{"linked-dir", "real-dir"}, []string{"linked-dir", "real-dir"}},
		{"file filter", SELECT_SINGLE_FILE, *filter,
			[]string{"file.txt", "linked-dir", "linked-file.txt", "real-dir", "real-dir/nested.txt"},
			[]string{"file.txt", "linked-file.txt", "real-dir/nested.txt"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			done := make(chan struct{})
			var scan_err error
			s := NewFileSystemScorer(root, "", tc.filter, tc.mode.OnlyDirs(), func(err error, complete bool) {
				if err != nil {
					scan_err = err
				}
				if complete {
					close(done)
				}
			})
			s.Start()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("file scan did not finish")
			}
			if scan_err != nil {
				t.Fatal(scan_err)
			}
			results, _ := s.Results()
			state := State{mode: tc.mode}
			var actual, selected []string
			for _, item := range results.RenderedMatches(CollectionIndex{}, -1) {
				actual = append(actual, item.text)
				if state.CanSelect(item) {
					selected = append(selected, item.text)
				}
			}
			slices.Sort(actual)
			slices.Sort(selected)
			if diff := cmp.Diff(tc.want, actual); diff != "" {
				t.Errorf("wrong choices:\n%s", diff)
			}
			if diff := cmp.Diff(tc.selected, selected); diff != "" {
				t.Errorf("wrong selectable choices:\n%s", diff)
			}
		})
	}
}

func TestIsDirectory(t *testing.T) {
	for _, tc := range []struct {
		ftype    fs.FileMode
		expected bool
	}{
		{0, false},
		{0o755, false},
		{fs.ModeDir, true},
		{fs.ModeSymlink, false},
		{fs.ModeSymlink | SymlinkToDir, true},
	} {
		if actual := is_directory(tc.ftype); actual != tc.expected {
			t.Fatalf("is_directory(%s) = %v, expected %v", tc.ftype, actual, tc.expected)
		}
	}
	tdir := t.TempDir()
	if err := os.Mkdir(filepath.Join(tdir, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("dir", filepath.Join(tdir, "link")); err != nil {
		t.Fatal(err)
	}
	if ftype := resolve_symlink_to_dir(filepath.Join(tdir, "link"), fs.ModeSymlink); !is_symlink_to_dir(ftype) {
		t.Fatalf("symlink to directory not resolved: %s", ftype)
	}
	if ftype := resolve_symlink_to_dir(filepath.Join(tdir, "missing"), fs.ModeSymlink); is_directory(ftype) {
		t.Fatalf("dangling symlink resolved as directory: %s", ftype)
	}
}

func TestSortedResults(t *testing.T) {
	r := NewSortedResults()
	idx := CollectionIndex{}
	m := func(items ...int) []*ResultItem {
		ans := make([]*ResultItem, len(items))
		for i, x := range items {
			ans[i] = &ResultItem{text: strconv.Itoa(x), score: CombinedScore(x)}
		}
		return ans
	}
	v := func(slice, pos, num int) []int {
		if num == 0 {
			num = r.Len()
		}
		return utils.Map(func(r *ResultItem) int { return int(r.score) }, r.RenderedMatches(CollectionIndex{slice, pos}, num))
	}
	tv := func(slice, pos, num int, expected ...int) {
		if diff := cmp.Diff(expected, v(slice, pos, num)); diff != "" {
			t.Fatalf("view failed for %v num:%d\n%s", CollectionIndex{slice, pos}, num, diff)
		}
	}
	tci := func(increment int, expected int) {
		orig := idx
		idx = r.IncrementIndexWithWrapAround(idx, increment)
		actual := int(r.At(idx).score)
		if actual != expected {
			t.Fatalf("increment: %d on %v failed\nexpected: %d actual: %d idx: %v", increment, orig, expected, actual, idx)
		}
	}
	dt := func(a, b CollectionIndex, expected int) {
		actual := r.distance(a, b)
		if expected != actual {
			t.Fatalf("distance on %v and %v failed\nexpected: %d actual: %d ", a, b, expected, actual)
		}
		if r.distance(b, a) != actual {
			t.Fatalf("distance on %v and %v not commutative %d != %d", a, b, actual, r.distance(b, a))
		}
	}
	tc := func(num_before, expected_new_before int, ci CollectionIndex, expected ...[]int) {
		ac, new_num_before, _ := r.SplitIntoColumns(func(int) int { return 2 }, 2, num_before, ci)
		actual := make([][]int, len(ac))
		for i, x := range ac {
			actual[i] = utils.Map(func(r *ResultItem) int { return int(r.score) }, x)
		}
		if expected_new_before != new_num_before {
			t.Fatalf("new_num_before not as expected for num_before: %d ci: %v\n%d != %d", num_before, ci, expected_new_before, new_num_before)
		}
		if diff := cmp.Diff(expected, actual); diff != "" {
			t.Fatalf("wrong columns for num_before: %d ci: %v\n%s", num_before, ci, diff)
		}
	}
	r.AddSortedSlice(m(10, 20, 30))
	r.AddSortedSlice(m(40, 50, 60))
	r.AddSortedSlice(m(70, 80, 90))

	tc(0, 0, CollectionIndex{}, []int{10, 20}, []int{30, 40})
	tc(1, 1, CollectionIndex{Pos: 1}, []int{10, 20}, []int{30, 40})
	tc(1, 1, CollectionIndex{Pos: 2}, []int{20, 30}, []int{40, 50})
	tc(2, 2, CollectionIndex{Pos: 2}, []int{10, 20}, []int{30, 40})
	tc(20, 2, CollectionIndex{Pos: 2}, []int{10, 20}, []int{30, 40})
	for num_before := range 4 {
		tc(num_before, 3, CollectionIndex{2, 2}, []int{60, 70}, []int{80, 90})
	}
	tc(1, 1, CollectionIndex{1, 1}, []int{40, 50}, []int{60, 70})

	dt(CollectionIndex{Pos: 0}, CollectionIndex{Pos: 2}, 2)
	dt(CollectionIndex{Pos: 0}, CollectionIndex{Slice: 1}, 3)
	dt(CollectionIndex{Pos: 0}, CollectionIndex{Slice: 1, Pos: 1}, 4)

	tv(0, 0, 0, 10, 20, 30, 40, 50, 60, 70, 80, 90)
	tv(0, 2, 3, 30, 40, 50)
	tv(0, 3, 3, 40, 50, 60)
	tv(1, 0, 4, 40, 50, 60, 70)

	tci(1, 20)
	tci(3, 50)
	tci(-1, 40)
	tci(-3, 10)
	tci(-2, 80)
	tci(3, 20)
	tci(9, 20)
	tci(-9, 20)

	r.AddSortedSlice(m(100, 110, 120))
	r.AddSortedSlice(m(41, 61, 71, 99))
	tv(0, 0, 0, 10, 20, 30, 40, 41, 50, 60, 61, 70, 71, 80, 90, 99, 100, 110, 120)
	r.AddSortedSlice(m(1, 2, 3))
	tv(0, 0, 0, 1, 2, 3, 10, 20, 30, 40, 41, 50, 60, 61, 70, 71, 80, 90, 99, 100, 110, 120)
	r.AddSortedSlice(m(1000, 2000))
	tv(0, 0, 0, 1, 2, 3, 10, 20, 30, 40, 41, 50, 60, 61, 70, 71, 80, 90, 99, 100, 110, 120, 1000, 2000)
}

func run_scoring(b *testing.B, depth, breadth int, query string) {

	root := node{name: string(os.PathSeparator)}
	root.generate_random_tree(depth, breadth)

	for b.Loop() {
		b.StopTimer()
		wg := sync.WaitGroup{}
		wg.Add(1)
		s := NewFileSystemScorer(string(os.PathSeparator), query, Filter{}, false, func(err error, is_complete bool) {
			if is_complete {
				wg.Done()
			}
		})
		s.dir_reader = root.ReadDir
		s.global_gitignore = ignorefiles.NewGitignore()
		b.StartTimer()
		s.Start()
		wg.Wait()
	}
	fmt.Println("\nnumber of iterations: ", b.N)
	fmt.Println("time per iteration:", b.Elapsed()/time.Duration(b.N))
}

// To run this benchmark with profiling use:
// go test -bench=FileNameScoringWithoutQuery -benchmem -cpuprofile=/tmp/cpu.prof -memprofile=/tmp/mem.prof github.com/kovidgoyal/kitty/kittens/choose_files -o /tmp/cfexe
func BenchmarkFileNameScoringWithoutQuery(b *testing.B) {
	run_scoring(b, 5, 20, "")
}

// To run this benchmark with profiling use:
// go test -bench=FileNameScoringWithQuery -benchmem -cpuprofile=/tmp/cpu.prof -memprofile=/tmp/mem.prof github.com/kovidgoyal/kitty/kittens/choose_files -o /tmp/cfexe
func BenchmarkFileNameScoringWithQuery(b *testing.B) {
	run_scoring(b, 5, 20, "abc")
}
