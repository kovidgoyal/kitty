package icat

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestErrorKeepsInputSequenceNumber(t *testing.T) {
	orig := output_channel
	defer func() { output_channel = orig }()
	output_channel = make(chan *image_data, 1)
	// the output loop in main() uses the sequence number to show the
	// results in the order the inputs were specified
	process_arg(input_arg{value: filepath.Join(t.TempDir(), "missing.png"), index: 3})
	imgd := <-output_channel
	if imgd.err == nil {
		t.Fatal("Processing a non-existent file did not report an error")
	}
	if imgd.input_sequence_number != 3 {
		t.Fatalf("The error for input number 3 was reported with sequence number: %d", imgd.input_sequence_number)
	}
}

func TestProcessSymlinkedDirectory(t *testing.T) {
	orig := opts
	defer func() { opts = orig }()
	opts = &Options{Stdin: "no"}
	tdir := t.TempDir()
	link := filepath.Join(tdir, "link")
	if err := os.Mkdir(filepath.Join(tdir, "pics"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tdir, "pics", "a.png"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("pics", link); err != nil {
		t.Fatal(err)
	}
	for _, arg := range []string{filepath.Join(tdir, "pics"), link, link + "/"} {
		results, err := process_dirs(arg)
		if err != nil {
			t.Fatal(err)
		}
		if len(results) != 1 || results[0].value != filepath.Join(arg, "a.png") {
			t.Fatalf("Incorrect images found in %s: %v", arg, results)
		}
	}
}

// TestDownloadStallTimeout checks that downloads from servers that stop
// sending data are aborted, while slow downloads that make progress are not.
//
//kitty:race
func TestDownloadStallTimeout(t *testing.T) {
	const timeout = 100 * time.Millisecond
	release := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/no-headers", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	mux.HandleFunc("/stalled-body", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("partial"))
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	mux.HandleFunc("/slow-body", func(w http.ResponseWriter, r *http.Request) {
		// takes longer than timeout overall but never stalls for that long
		for range 5 {
			_, _ = w.Write([]byte("x"))
			w.(http.Flusher).Flush()
			time.Sleep(timeout / 3)
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	defer close(release)

	for _, path := range []string{"/no-headers", "/stalled-body"} {
		data, action, err := download_url(srv.URL+path, timeout)
		if err == nil {
			t.Fatalf("Download of %s did not fail, got: %q", path, data)
		}
		if !strings.Contains(err.Error(), "no data received") {
			t.Fatalf("Download of %s failed with an unexpected error: %s: %v", path, action, err)
		}
	}
	data, _, err := download_url(srv.URL+"/slow-body", timeout)
	if err != nil {
		t.Fatalf("Slow download failed: %v", err)
	}
	if string(data) != "xxxxx" {
		t.Fatalf("Slow download returned wrong data: %q", data)
	}
}

func TestProcessDirectoryViaParentOfSymlink(t *testing.T) {
	orig := opts
	defer func() { opts = orig }()
	opts = &Options{Stdin: "no"}
	tdir := t.TempDir()
	for _, d := range []string{"a/b", "a/sub", "c"} {
		if err := os.MkdirAll(filepath.Join(tdir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"a/top.png", "a/sub/nested.png"} {
		if err := os.WriteFile(filepath.Join(tdir, f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(tdir, "a", "b"), filepath.Join(tdir, "c", "link")); err != nil {
		t.Fatal(err)
	}
	// link/.. is "a", not "c", so the paths must not be cleaned lexically
	arg := tdir + "/c/link/.."
	results, err := process_dirs(arg)
	if err != nil {
		t.Fatal(err)
	}
	actual := make([]string, len(results))
	for i, r := range results {
		actual[i] = r.value
	}
	if expected := []string{arg + "/sub/nested.png", arg + "/top.png"}; !slices.Equal(expected, actual) {
		t.Fatalf("Incorrect images found: %v != %v", expected, actual)
	}
}

func TestAbsolutePathIsNotCleaned(t *testing.T) {
	t.Chdir(t.TempDir())
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	actual, err := absolute_path("link/../a.png")
	if err != nil {
		t.Fatal(err)
	}
	if expected := cwd + "/link/../a.png"; actual != expected {
		t.Fatalf("%s != %s", expected, actual)
	}
}
