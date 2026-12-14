package icat

import (
	"path/filepath"
	"testing"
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
