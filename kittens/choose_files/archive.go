package choose_files

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/kovidgoyal/go-parallel"
	"github.com/kovidgoyal/kitty/tools/archive"
)

var _ = fmt.Print

func IsSupportedArchiveFile(abspath string) bool {
	name := strings.ToLower(filepath.Base(abspath))
	ext := filepath.Ext(name)
	switch ext {
	case ".zip", ".tgz", ".tbz2", ".tzst", ".txz", ".rar":
		return true
	case ".gz", ".bz2", ".zst", ".xz":
		name = name[:len(name)-len(ext)]
		ext = filepath.Ext(name)
		return ext == ".tar"
	default:
		return false
	}
}

type archive_preview struct {
	path             string
	metadata         fs.FileInfo
	WakeupMainThread func() bool
	ch               chan *MessagePreview
	mp               *MessagePreview
}

// The maximum number of entries shown in an archive preview, including the
// blank separator line
const max_archive_entries = 500

// The most data of an archive that is decompressed to find its entries, as
// previews are made without being asked for
const max_archive_unpacked_size = 256 << 20

// The names of the first entries in the archive, after a blank separator line,
// those that could be read, if there is an error
func list_archive(path string) (names []string, err error) {
	names = []string{""}
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return
	}
	err = archive.New(f, st.Size(), archive.Detect(f, st.Size()), path).List(context.Background(), max_archive_unpacked_size, func(e archive.Entry) bool {
		names = append(names, archive.DisplayName(e.Name))
		return len(names) < max_archive_entries
	})
	return
}

// render runs in a worker goroutine. It must send its result only on output
// and never access p.ch or p.mp, as those are owned by the main thread.
func (p *archive_preview) render(output chan<- *MessagePreview, base *MessagePreview) {
	var result *MessagePreview
	// Send the result from here so that exactly one result is sent even if
	// something, including one of the deferred Close() calls below, panics.
	defer func() {
		if r := recover(); r != nil {
			result = NewFileMetadataPreviewWithError(p.path, p.metadata, fmt.Errorf("Failed to read the archive with error: %w", parallel.Format_stacktrace_on_panic(r, 1)))
		}
		output <- result
		close(output)
		p.WakeupMainThread()
	}()
	names, err := list_archive(p.path)
	if err != nil && len(names) < 2 {
		result = NewFileMetadataPreviewWithError(p.path, p.metadata, fmt.Errorf("Failed to read the archive with error: %w", err))
		return
	}
	mp := *base
	mp.trailers = append(mp.trailers, names...)
	result = &mp
}

func (p *archive_preview) IsReady() bool                         { return true }
func (p *archive_preview) Unload()                               {}
func (p *archive_preview) IsValidForColorScheme(light bool) bool { return true }
func (p *archive_preview) String() string                        { return fmt.Sprintf("ArchivePreview{%s}", p.path) }

func (p *archive_preview) Render(h *Handler, x, y, width, height int) {
	if p.ch != nil {
		select {
		case mp := <-p.ch:
			p.mp = mp
			p.ch = nil
		default:
		}
	}
	p.mp.Render(h, x, y, width, height)
}

func NewArchivePeview(
	abspath string, metadata fs.FileInfo, opts Settings, WakeupMainThread func() bool,
) Preview {
	mp := NewFileMetadataPreview(abspath, metadata)
	ans := &archive_preview{
		path: abspath, metadata: metadata, WakeupMainThread: WakeupMainThread, ch: make(chan *MessagePreview, 1), mp: mp,
	}
	go ans.render(ans.ch, mp)
	return ans
}
