// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package utils

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/ulikunitz/xz"
)

var _ = fmt.Print

func TestDownloadToFile(t *testing.T) {
	plain := bytes.Repeat([]byte("some data "), 10000)
	b := bytes.Buffer{}
	w, err := xz.NewWriter(&b)
	if err == nil {
		if _, err = w.Write(plain); err == nil {
			err = w.Close()
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	compressed := b.Bytes()
	files := map[string][]byte{
		"/both": plain, "/both.xz": compressed, "/plain": plain, "/only-xz.xz": compressed,
		"/bad": plain, "/bad.xz": []byte("not compressed"), "/truncated": plain, "/truncated.xz": compressed[:len(compressed)-20],
	}
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.URL.Path)
		if data, found := files[r.URL.Path]; found {
			_, _ = w.Write(data)
		} else {
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	dir := t.TempDir()
	dest := filepath.Join(dir, "dest")
	download := func(path string, try_xz bool, report ReportFunc) (string, error) {
		t.Helper()
		requests = nil
		if err := os.WriteFile(dest, []byte("old"), 0o700); err != nil {
			t.Fatal(err)
		}
		err := DownloadToFile(dest, server.URL+path, try_xz, report, nil)
		data, rerr := os.ReadFile(dest)
		if rerr != nil {
			t.Fatal(rerr)
		}
		if entries, rerr := os.ReadDir(dir); rerr != nil || len(entries) != 1 {
			t.Fatalf("Temporary files were left behind: %v error: %v", entries, rerr)
		}
		if s, rerr := os.Stat(dest); rerr != nil || s.Mode().Perm() != 0o700 {
			t.Fatalf("The permissions were not preserved: %v error: %v", s, rerr)
		}
		return string(data), err
	}
	for _, x := range []struct {
		path     string
		try_xz   bool
		requests []string
	}{
		{"/both", false, []string{"/both"}},
		{"/both", true, []string{"/both.xz"}},
		{"/only-xz", true, []string{"/only-xz.xz"}},
		{"/plain", true, []string{"/plain.xz", "/plain"}},
		{"/bad", true, []string{"/bad.xz", "/bad"}},
		{"/truncated", true, []string{"/truncated.xz", "/truncated"}},
	} {
		if data, err := download(x.path, x.try_xz, nil); err != nil || data != string(plain) || !slices.Equal(requests, x.requests) {
			t.Errorf("Downloading %s with try_xz: %v failed, got %d bytes with error: %v and requests: %v", x.path, x.try_xz, len(data), err, requests)
		}
	}
	if data, err := download("/missing", true, nil); err == nil || data != "old" {
		t.Errorf("Unexpected result for a missing file: %d bytes with error: %v", len(data), err)
	}
	canceled := errors.New("canceled")
	if data, err := download("/both", true, func(done, total uint64) error { return canceled }); err != canceled || data != "old" || len(requests) != 1 {
		t.Errorf("Unexpected result when canceled: %d bytes with error: %v and requests: %v", len(data), err, requests)
	}
}
