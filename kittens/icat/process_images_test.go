package icat

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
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
