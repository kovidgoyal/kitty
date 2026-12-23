// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package at

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/google/go-cmp/cmp"

	"github.com/kovidgoyal/kitty/3rdparty/go/base64"
	"github.com/kovidgoyal/kitty/tools/utils"
)

func TestSendTextPasteChunks(t *testing.T) {
	x := strings.Repeat("x", 2048)
	for _, tc := range []struct {
		name     string
		input    io.Reader
		expected []string
	}{
		{"empty", strings.NewReader(""), []string{""}},
		{"single", strings.NewReader(x), []string{x}},
		{"data_with_eof", iotest.DataErrReader(strings.NewReader("abc")), []string{"abc"}},
		{"large", strings.NewReader(x + "y"), []string{x, "y", ""}},
		{"multiple_sources", io.MultiReader(strings.NewReader("a"), bytes.NewReader(nil), strings.NewReader("b")), []string{"a", "b", ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			io_data := rc_io_data{rc: &utils.RemoteControlCmd{Payload: send_text_json_type{}}}
			next := make_paste_gen(tc.input)
			var actual []string
			ids := utils.NewSet[string]()
			for finished := false; !finished; {
				var err error
				if finished, err = next(&io_data); err != nil {
					t.Fatal(err)
				}
				payload := io_data.rc.Payload.(send_text_json_type)
				data, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(string(payload.Data), "base64:"))
				if err != nil {
					t.Fatal(err)
				}
				actual = append(actual, string(data))
				ids.Add(string(payload.Stream_id))
			}
			if diff := cmp.Diff(tc.expected, actual); diff != "" {
				t.Fatalf("Incorrect chunks:\n%s", diff)
			}
			// all chunks share a stream id, which is only used when there is more than one
			if ids.Len() != 1 || ids.Has("") != (len(tc.expected) == 1) {
				t.Fatalf("Incorrect stream ids: %v", ids.AsSlice())
			}
		})
	}
}
