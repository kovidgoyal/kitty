// License: GPLv3 Copyright: 2022, Kovid Goyal, <kovid at kovidgoyal.net>

package utils

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"

	"github.com/ulikunitz/xz"
)

var _ = fmt.Print

type ReportFunc = func(done, total uint64) error

type write_counter struct {
	done, total uint64
	report      ReportFunc
}

func (self *write_counter) Write(p []byte) (int, error) {
	n := len(p)
	self.done += uint64(n)
	if self.report != nil {
		err := self.report(self.done, self.total)
		if err != nil {
			return 0, err
		}
	}
	return n, nil
}

func DownloadToWriter(url string, dest io.Writer, progress_callback ReportFunc) error {
	return download_to_writer(url, dest, progress_callback, false)
}

// The progress reported is of the compressed data
func download_to_writer(url string, dest io.Writer, progress_callback ReportFunc, decompress_xz bool) error {
	resp, err := http.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("The server responded with the HTTP error: %s", resp.Status)
	}
	wc := write_counter{report: progress_callback}
	cl, err := strconv.Atoi(resp.Header.Get("Content-Length"))
	if err == nil {
		wc.total = uint64(cl)
	}
	var src io.Reader = io.TeeReader(resp.Body, &wc)
	if decompress_xz {
		if src, err = xz.NewReader(bufio.NewReaderSize(src, 64*1024)); err != nil {
			return err
		}
	}
	_, err = io.Copy(dest, src)
	if err != nil {
		return err
	}
	return nil
}

func DownloadAsSlice(url string, progress_callback ReportFunc) (data []byte, err error) {
	b := bytes.Buffer{}
	b.Grow(4096)
	err = DownloadToWriter(url, &b, progress_callback)
	if err == nil {
		return b.Bytes(), nil
	}
	return nil, err
}

func download_to_file(dest *os.File, url string, try_xz bool, progress_callback ReportFunc) error {
	if try_xz {
		var canceled error
		err := download_to_writer(url+".xz", dest, func(done, total uint64) error {
			if progress_callback != nil {
				canceled = progress_callback(done, total)
			}
			return canceled
		}, true)
		if err == nil {
			return nil
		}
		if canceled != nil {
			return canceled
		}
		// It does not exist or could not be decompressed. Any other problem will also occur below.
		if err = dest.Truncate(0); err != nil {
			return err
		}
		if _, err = dest.Seek(0, io.SeekStart); err != nil {
			return err
		}
	}
	return DownloadToWriter(url, dest, progress_callback)
}

// Replace destpath, which must exist, with the contents of url. When try_xz is true, the xz compressed
// version of the file, at the same URL with .xz appended, is used if possible.
func DownloadToFile(destpath, url string, try_xz bool, progress_callback ReportFunc, temp_file_path_callback func(string)) error {
	destpath, err := filepath.EvalSymlinks(destpath)
	if err != nil {
		return err
	}
	dest, err := os.CreateTemp(filepath.Dir(destpath), filepath.Base(destpath)+".partial-download.")
	if err != nil {
		return err
	}
	if temp_file_path_callback != nil {
		temp_file_path_callback(dest.Name())
	}
	dest_removed := false
	defer func() {
		dest.Close()
		if !dest_removed {
			os.Remove(dest.Name())
		}
	}()
	if err = download_to_file(dest, url, try_xz, progress_callback); err != nil {
		return err
	}
	if err = dest.Close(); err != nil {
		return err
	}
	fi, err := os.Stat(destpath)
	if err == nil {
		err = os.Chmod(dest.Name(), fi.Mode().Perm())
		if err != nil {
			return err
		}
	}
	if err != nil {
		return err
	}
	err = os.Rename(dest.Name(), destpath)
	if err != nil {
		return err
	}
	dest_removed = true
	return nil
}
