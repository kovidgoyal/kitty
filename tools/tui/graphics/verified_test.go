// License: GPLv3 Copyright: 2027, Kovid Goyal, <kovid at kovidgoyal.net>

package graphics

import (
	"fmt"
	"strings"
	"testing"
)

func TestVerifiedMedia(t *testing.T) {
	data := make([]byte, 3*200*100)
	for _, c := range []struct {
		memory, files string
		expected      GRT_t
	}{
		{"OK", "OK", GRT_transmission_verified_sharedmem},
		{"EINVAL:unknown", "OK", GRT_transmission_verified_tempfile},
		{"EINVAL:unknown", "EINVAL:unknown", GRT_transmission_direct},
		{"", "", GRT_transmission_direct},
	} {
		m := VerifiedMedia{}
		var queries strings.Builder
		if err := m.WriteQueries(&queries, 7); err != nil {
			t.Fatal(err)
		}
		if m.memory_id == 0 || m.files_id == 0 {
			t.Skip("shared memory or temporary files are not available")
		}
		for id, medium := range map[int]string{7: "S", 8: "T"} {
			if q := queries.String(); !strings.Contains(q, "t="+medium) || !strings.Contains(q, fmt.Sprintf("i=%d", id)) {
				t.Fatalf("queries: %q", q)
			}
		}
		for id, reply := range map[int]string{7: c.memory, 8: c.files} {
			if reply != "" && !m.HandleResponse(GraphicsCommandFromAPC(fmt.Appendf(nil, "Gi=%d;%s", id, reply))) {
				t.Fatalf("reply %d not handled", id)
			}
		}
		if m.HandleResponse(GraphicsCommandFromAPC([]byte("Gi=9;OK"))) {
			t.Fatal("reply to something else handled")
		}
		gc := GraphicsCommand{}
		gc.SetImageId(1).SetFormat(GRT_format_rgb).SetDataWidth(200).SetDataHeight(100)
		medium := func(text string) GRT_t {
			g := GraphicsCommandFromAPC([]byte(strings.TrimPrefix(text[:strings.Index(text, "\x1b\\")], "\x1b_")))
			return g.Transmission()
		}
		if got := medium(m.Transmit(gc, data)); got != c.expected {
			t.Fatalf("%+v: transmitted with %s", c, got)
		}
		gc.SetDataWidth(1).SetDataHeight(1)
		if got := medium(m.Transmit(gc, data[:3])); got != GRT_transmission_direct {
			t.Fatalf("small image transmitted with %s", got)
		}
		m.Cleanup()
		if len(m.temp) != 0 {
			t.Fatal("not cleaned up")
		}
	}
}
