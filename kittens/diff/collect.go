// License: GPLv3 Copyright: 2023, Kovid Goyal, <kovid at kovidgoyal.net>

package diff

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unicode/utf8"

	"github.com/kovidgoyal/kitty/tools/utils"
	"github.com/kovidgoyal/kitty/tools/utils/images"
)

var _ = fmt.Print
var path_name_map, remote_dirs map[string]string

var mimetypes_cache, data_cache *utils.LRUCache[string, string]
var size_cache *utils.LRUCache[string, int64]
var lines_cache *utils.LRUCache[string, []string]
var light_highlighted_lines_cache *utils.LRUCache[string, []string]
var dark_highlighted_lines_cache *utils.LRUCache[string, []string]
var is_text_cache *utils.LRUCache[string, bool]
var link_cache *utils.LRUCache[string, link_info]

func init_caches() {
	path_name_map = make(map[string]string, 32)
	remote_dirs = make(map[string]string, 32)
	const sz = 0 // no limit, all files being shown are needed every time they are rendered
	size_cache = utils.NewLRUCache[string, int64](sz)
	mimetypes_cache = utils.NewLRUCache[string, string](sz)
	data_cache = utils.NewLRUCache[string, string](sz)
	is_text_cache = utils.NewLRUCache[string, bool](sz)
	lines_cache = utils.NewLRUCache[string, []string](sz)
	light_highlighted_lines_cache = utils.NewLRUCache[string, []string](sz)
	dark_highlighted_lines_cache = utils.NewLRUCache[string, []string](sz)
	link_cache = utils.NewLRUCache[string, link_info](sz)
}

func add_remote_dir(path, hostname string) {
	remote_dirs[path] = hostname
}

type link_info struct {
	target          string
	compare_as_link bool
}

// link_target returns the target of path if it is a symlink that cannot be read
// as a file, that is, a broken one or one pointing to a directory. Such symlinks
// are compared by their targets, like git does. All other symlinks are followed.
func link_target(path string) (string, bool) {
	ans := link_cache.MustGetOrCreate(path, func(path string) (ans link_info) {
		if s, err := os.Lstat(path); err != nil || s.Mode()&fs.ModeSymlink == 0 {
			return
		}
		s, err := os.Stat(path)
		broken := errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.ELOOP)
		if broken || (err == nil && s.IsDir()) {
			// on failure the path is read as a file, which reports the error
			if target, err := os.Readlink(path); err == nil {
				ans = link_info{target, true}
			}
		}
		return
	})
	return ans.target, ans.compare_as_link
}

func stat_for_path(path string) (fs.FileInfo, error) {
	if _, is_link := link_target(path); is_link {
		return os.Lstat(path)
	}
	return os.Stat(path)
}

func mimetype_for_path(path string) string {
	return mimetypes_cache.MustGetOrCreate(path, func(path string) string {
		mt := utils.GuessMimeTypeWithFileSystemAccess(path)
		if mt == "" {
			mt = "application/octet-stream"
		}
		if utils.KnownTextualMimes[mt] {
			if _, a, found := strings.Cut(mt, "/"); found {
				mt = "text/" + a
			}
		}
		return mt
	})
}

func data_for_path(path string) (string, error) {
	return data_cache.GetOrCreate(path, func(path string) (string, error) {
		if target, is_link := link_target(path); is_link {
			return target, nil
		}
		ans, err := os.ReadFile(path)
		return utils.UnsafeBytesToString(ans), err
	})
}

func size_for_path(path string) (int64, error) {
	return size_cache.GetOrCreate(path, func(path string) (int64, error) {
		if target, is_link := link_target(path); is_link {
			return int64(len(target)), nil
		}
		s, err := os.Stat(path)
		if err != nil {
			return 0, err
		}
		return s.Size(), nil
	})
}

func is_image(path string) bool {
	if _, is_link := link_target(path); is_link {
		return false
	}
	return strings.HasPrefix(mimetype_for_path(path), "image/")
}

func is_path_text(path string) bool {
	return is_text_cache.MustGetOrCreate(path, func(path string) bool {
		if is_image(path) {
			return false
		}
		s1, err := os.Stat(path)
		if err == nil {
			s2, err := os.Stat("/dev/null")
			if err == nil && os.SameFile(s1, s2) {
				return false
			}
		}
		d, err := data_for_path(path)
		if err != nil {
			return false
		}
		return utf8.ValidString(d)
	})
}

func text_to_lines(text string) []string {
	lines := make([]string, 0, 512)
	splitlines_like_git(text, false, func(line string) { lines = append(lines, line) })
	return lines
}

// sanitize replaces control codes, and the bidirectional controls that can
// make code look like it does something other than what it does
func sanitize(text string) string {
	return utils.ReplaceBidiControls(utils.ReplaceControlCodes(text, conf.Replace_tab_by, "\n"))
}

func lines_for_path(path string) ([]string, error) {
	return lines_cache.GetOrCreate(path, func(path string) ([]string, error) {
		ans, err := data_for_path(path)
		if err != nil {
			return nil, err
		}
		return text_to_lines(sanitize(ans)), nil
	})
}

func highlighted_lines_for_path(path string) ([]string, error) {
	plain_lines, err := lines_for_path(path)
	if err != nil {
		return nil, err
	}
	var ans []string
	var found bool
	if use_light_colors {
		ans, found = light_highlighted_lines_cache.Get(path)
	} else {
		ans, found = dark_highlighted_lines_cache.Get(path)
	}
	if found && len(ans) == len(plain_lines) {
		return ans, nil
	}
	return plain_lines, nil
}

type Collection struct {
	changes, renames, type_map map[string]string
	adds, removes              *utils.Set[string]
	all_paths                  []string
	paths_to_highlight         *utils.Set[string]
	added_count, removed_count int
}

func (self *Collection) add_change(left, right string) {
	self.changes[left] = right
	self.all_paths = append(self.all_paths, left)
	self.paths_to_highlight.Add(left)
	self.paths_to_highlight.Add(right)
	self.type_map[left] = `diff`
}

func (self *Collection) add_rename(left, right string) {
	self.renames[left] = right
	self.all_paths = append(self.all_paths, left)
	self.type_map[left] = `rename`
}

func (self *Collection) add_add(right string) {
	self.adds.Add(right)
	self.all_paths = append(self.all_paths, right)
	self.paths_to_highlight.Add(right)
	self.type_map[right] = `add`
	if is_path_text(right) {
		num, _ := lines_for_path(right)
		self.added_count += len(num)
	}
}

func (self *Collection) add_removal(left string) {
	self.removes.Add(left)
	self.all_paths = append(self.all_paths, left)
	self.paths_to_highlight.Add(left)
	self.type_map[left] = `removal`
	if is_path_text(left) {
		num, _ := lines_for_path(left)
		self.removed_count += len(num)
	}
}

func (self *Collection) finalize() {
	utils.StableSortWithKey(self.all_paths, func(path string) string {
		return path_name_map[path]
	})
}

func (self *Collection) Len() int { return len(self.all_paths) }

func (self *Collection) Items() int { return len(self.all_paths) }

func (self *Collection) Apply(f func(path, typ, changed_path string) error) error {
	for _, path := range self.all_paths {
		typ := self.type_map[path]
		changed_path := ""
		switch typ {
		case "diff":
			changed_path = self.changes[path]
		case "rename":
			changed_path = self.renames[path]
		}
		if err := f(path, typ, changed_path); err != nil {
			return err
		}
	}
	return nil
}

func allowed(path string, patterns ...string) bool {
	name := filepath.Base(path)
	for _, pat := range patterns {
		if matched, err := filepath.Match(pat, name); err == nil && matched {
			return false
		}
	}
	return true
}

func remote_hostname(path string) (string, string) {
	for q, val := range remote_dirs {
		if strings.HasPrefix(path, q) {
			return q, val
		}
	}
	return "", ""
}

func resolve_remote_name(path, defval string) string {
	remote_dir, rh := remote_hostname(path)
	if remote_dir != "" && rh != "" {
		r, err := filepath.Rel(remote_dir, path)
		if err == nil {
			return rh + ":" + r
		}
	}
	return defval
}

func walk(base string, patterns []string, names *utils.Set[string], pmap, path_name_map map[string]string) error {
	base, err := filepath.Abs(base)
	if err != nil {
		return err
	}
	// A trailing separator makes WalkDir's Lstat follow a symlink at the
	// root without following symlinks to directories inside the tree.
	return filepath.WalkDir(base+utils.Sep, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		is_allowed := allowed(path, patterns...)
		if !is_allowed {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		path, err = filepath.Abs(path)
		if err != nil {
			return err
		}
		name, err := filepath.Rel(base, path)
		if err != nil {
			return err
		}
		if link_cache != nil && d.Type()&fs.ModeSymlink == 0 {
			link_cache.Set(path, link_info{}) // avoid an lstat() per file later
		}
		if name != "." {
			path_name_map[path] = name
			names.Add(name)
			pmap[name] = path
		}
		return nil
	})
}

func (self *Collection) collect_files(left, right string) error {
	left_names, right_names := utils.NewSet[string](16), utils.NewSet[string](16)
	left_path_map, right_path_map := make(map[string]string, 16), make(map[string]string, 16)
	left_path_name_map, right_path_name_map := make(map[string]string), make(map[string]string)
	var lerr, rerr error
	var wg sync.WaitGroup
	wg.Go(func() { lerr = walk(left, conf.Ignore_name, left_names, left_path_map, left_path_name_map) })
	wg.Go(func() { rerr = walk(right, conf.Ignore_name, right_names, right_path_map, right_path_name_map) })
	wg.Wait()
	maps.Copy(path_name_map, left_path_name_map)
	maps.Copy(path_name_map, right_path_name_map)
	if err := cmp.Or(lerr, rerr); err != nil {
		return err
	}
	common_names := left_names.Intersect(right_names)
	common := utils.Sort(common_names.AsSlice(), strings.Compare)
	is_changed := make([]bool, len(common))
	if err := for_each_in_parallel(num_file_readers, len(common), func(i int) (err error) {
		l, r := left_path_map[common[i]], right_path_map[common[i]]
		if is_changed[i], err = are_files_different(l, r); is_changed[i] {
			is_path_text(l)
			is_path_text(r)
		}
		return
	}); err != nil {
		return err
	}
	for i, name := range common {
		if is_changed[i] {
			self.add_change(left_path_map[name], right_path_map[name])
		}
	}
	// The files present on only one side
	paths := []string{}
	for _, name := range utils.Sort(left_names.Subtract(common_names).AsSlice(), strings.Compare) {
		paths = append(paths, left_path_map[name])
	}
	num_removed := len(paths)
	for _, name := range utils.Sort(right_names.Subtract(common_names).AsSlice(), strings.Compare) {
		paths = append(paths, right_path_map[name])
	}
	data, renamed := make([]string, len(paths)), make([]bool, len(paths))
	if err := for_each_in_parallel(num_file_readers, len(paths), func(i int) (err error) {
		data[i], err = data_for_path(paths[i])
		return
	}); err != nil {
		return err
	}
	type rename_key struct {
		data, name string
		is_link    bool
	}
	// Pair files that also have the same name first, so that they are not
	// claimed by some other file with the same contents
	for _, same_name_only := range []bool{true, false} {
		added := make(map[rename_key][]int, len(paths)-num_removed)
		key_for := func(i int) rename_key {
			_, is_link := link_target(paths[i])
			return rename_key{data[i], utils.IfElse(same_name_only, filepath.Base(paths[i]), ""), is_link}
		}
		for i := num_removed; i < len(paths); i++ {
			if !renamed[i] {
				added[key_for(i)] = append(added[key_for(i)], i)
			}
		}
		for i := range num_removed {
			if candidates := added[key_for(i)]; !renamed[i] && len(candidates) > 0 {
				self.add_rename(paths[i], paths[candidates[0]])
				renamed[i], renamed[candidates[0]] = true, true
				added[key_for(i)] = candidates[1:]
			}
		}
	}
	if err := for_each_in_parallel(0, len(paths), func(i int) error {
		if !renamed[i] && is_path_text(paths[i]) {
			_, _ = lines_for_path(paths[i]) // cache them
		}
		return nil
	}); err != nil {
		return err
	}
	for i, path := range paths {
		switch {
		case renamed[i]:
		case i < num_removed:
			self.add_removal(path)
		default:
			self.add_add(path)
		}
	}
	return nil
}

// more threads just contend for locks in the kernel when reading many files
var num_file_readers = min(utils.IfElse(runtime.GOOS == "darwin", 4, 8), runtime.NumCPU())

// Call f for 0 to num-1 in num_threads threads, or one per CPU if zero, stopping at the first error
func for_each_in_parallel(num_threads, num int, f func(i int) error) (err error) {
	var once sync.Once
	ctx := images.Context{}
	ctx.SetNumberOfThreads(num_threads)
	if perr := ctx.SafeParallel(0, num, func(nums <-chan int) {
		for i := range nums {
			if ferr := f(i); ferr != nil {
				once.Do(func() { err = ferr })
				for range nums {
				}
			}
		}
	}); perr != nil {
		return perr
	}
	return
}

var compare_buffers = sync.Pool{New: func() any { return new([2][32 * 1024]byte) }}

func are_files_different(left, right string) (bool, error) {
	_, left_is_link := link_target(left)
	_, right_is_link := link_target(right)
	if left_is_link || right_is_link {
		ld, lerr := data_for_path(left)
		rd, rerr := data_for_path(right)
		lstat, lstat_err := stat_for_path(left)
		rstat, rstat_err := stat_for_path(right)
		if err := cmp.Or(lerr, rerr, lstat_err, rstat_err); err != nil {
			return false, err
		}
		return ld != rd || lstat.Mode() != rstat.Mode(), nil
	}
	l, err := os.Open(left)
	if err != nil {
		return false, err
	}
	defer l.Close()
	r, err := os.Open(right)
	if err != nil {
		return false, err
	}
	defer r.Close()
	lstat, lerr := l.Stat()
	rstat, rerr := r.Stat()
	if err := cmp.Or(lerr, rerr); err != nil {
		return false, err
	}
	if lstat.Mode() != rstat.Mode() {
		return true, nil
	}
	bufs := compare_buffers.Get().(*[2][32 * 1024]byte)
	defer compare_buffers.Put(bufs)
	lbuf, rbuf := bufs[0][:], bufs[1][:]
	for {
		ln, lerr := io.ReadFull(l, lbuf)
		rn, rerr := io.ReadFull(r, rbuf)
		for _, err := range []error{lerr, rerr} {
			if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
				return false, err
			}
		}
		if !bytes.Equal(lbuf[:ln], rbuf[:rn]) {
			return true, nil
		}
		if lerr != nil {
			return false, nil
		}
	}
}

func create_collection(left, right string) (ans *Collection, err error) {
	ans = &Collection{
		changes:            make(map[string]string),
		renames:            make(map[string]string),
		type_map:           make(map[string]string),
		adds:               utils.NewSet[string](32),
		removes:            utils.NewSet[string](32),
		paths_to_highlight: utils.NewSet[string](32),
		all_paths:          make([]string, 0, 32),
	}
	left_stat, err := os.Stat(left)
	if err != nil {
		return nil, err
	}
	if left_stat.IsDir() {
		err = ans.collect_files(left, right)
		if err != nil {
			return nil, err
		}
	} else {
		pl, err := filepath.Abs(left)
		if err != nil {
			return nil, err
		}
		pr, err := filepath.Abs(right)
		if err != nil {
			return nil, err
		}
		path_name_map[pl] = resolve_remote_name(pl, left)
		path_name_map[pr] = resolve_remote_name(pr, right)
		ans.add_change(pl, pr)
	}
	ans.finalize()
	return ans, err
}
