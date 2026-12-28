package choose_files

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/text/language"
	"golang.org/x/text/message"

	"github.com/kovidgoyal/kitty/tools/tui"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/tui/readline"
)

//kitty:race
func TestDrawingOnSmallScreens(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"a.txt", "b日本語.jpg", "c.png"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, query := range []string{"", "no matches"} {
		lp, err := loop.New()
		if err != nil {
			t.Fatal(err)
		}
		h := Handler{
			lp: lp, state: State{current_dir: root, search_text: query, show_preview: true}, err_chan: make(chan error, 8),
			msg_printer: message.NewPrinter(language.English), spinner: tui.NewSpinner("dots"), search_rl: readline.New(lp, readline.RlInit{}),
		}
		s := NewFileSystemScorer(root, query, Filter{}, false, func(err error, complete bool) {
			if err != nil {
				t.Error(err)
			}
		})
		h.result_manager = &ResultManager{settings: &h.state, scorer: s}
		h.preview_manager = NewPreviewManager(h.err_chan, &h.state, func() bool { return true })
		s.Start()
		s.current_worker_wait.Wait()
		for _, width := range []int{1, 2, 3, 5, 8, 10, 17, 18, 19, 20, 25, 80, 100} {
			for height := range 12 {
				h.screen_size = ScreenSize{width: width, height: height + 1, cell_width: 8, cell_height: 16}
				if err := h.draw_screen(); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}

func TestMovingInSortedResults(t *testing.T) {
	s := NewSortedResults()
	for _, amt := range []int{-3, -1, 0, 1, 3} {
		if idx, _ := s.IncrementIndexWithWrapAroundAndCheck(CollectionIndex{Pos: 1}, amt); idx != (CollectionIndex{}) {
			t.Fatalf("moved to %v in empty results", idx)
		}
	}
	items := make([]*ResultItem, 10)
	for i := range items {
		items[i] = &ResultItem{text: string(rune('0' + i))}
		items[i].score.Set_index(uint32(i))
	}
	s.AddSortedSlice(items[:4])
	s.AddSortedSlice(items[4:])
	at := func(text string) (ans CollectionIndex) {
		for s.At(ans).text != text {
			ans = s.IncrementIndexWithWrapAround(ans, 1)
		}
		return
	}
	for _, tc := range []struct{ start, wanted, expected string }{
		{"3", "19", "1"}, {"3", "5", "5"}, {"6", "0", "0"}, {"5", "17", "7"}, {"0", "", ""}, {"9", "9", ""},
	} {
		actual := ""
		if idx := s.Closest(at(tc.start), func(r *ResultItem) bool {
			for _, x := range tc.wanted {
				if string(x) == r.text {
					return true
				}
			}
			return false
		}); idx != nil {
			actual = s.At(*idx).text
		}
		if actual != tc.expected {
			t.Fatalf("closest to %s in %#v: %#v != %#v", tc.start, tc.wanted, actual, tc.expected)
		}
	}
}
