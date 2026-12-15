// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/vt"
)

// The escape codes in the text, without ESC _ and ESC \
func apc_payloads(text string) (ans []string) {
	for _, code := range strings.SplitAfter(text, "\x1b\\") {
		if strings.HasPrefix(code, "\x1b_") {
			ans = append(ans, code[2:len(code)-2])
		}
	}
	return
}

// Saving the scrollback, with the data of the images kitty copied to the
// window of the pager, which it reads with the token kitty gives it. A vt.Screen
// stands in for kitty.
func TestSaveWithImages(t *testing.T) {
	// an image large enough to be read in more than one chunk
	pixels := make([]byte, 3*2000*2)
	for i := range pixels {
		pixels[i] = byte(i * 7)
	}
	kitty, err := vt.NewScreen(10, 5, 0)
	if err != nil {
		t.Fatal(err)
	}
	var replies strings.Builder
	kitty.Output = &replies
	kp := vt.NewParser(kitty)
	kp.Parse([]byte("\x1b_Ga=t,q=2,i=7,f=24,s=2000,v=2;" + base64.StdEncoding.EncodeToString(pixels) + "\x1b\\"))

	s := NewSource()
	text := "a\x1b_Ga=p,q=2,C=1,i=7,p=0,x=0,y=0,w=2000,h=2,c=0,r=0,X=0,Y=0,z=0\x1b\\b\n" +
		"c\x1b_Ga=p,q=2,C=1,i=8,p=0,x=0,y=0,w=10,h=10,c=0,r=0,X=0,Y=0,z=0\x1b\\\n"
	s.Feed([]byte(text))
	a := new_test_app(t, s, false)
	a.timers = &idle_timers{}
	term := new_sim_terminal(t, 10, 3)
	a.term = term
	dir := t.TempDir()

	// without a token only the input is saved
	if err = a.save(filepath.Join(dir, "plain")); err != nil {
		t.Fatal(err)
	}
	if saved, _ := os.ReadFile(filepath.Join(dir, "plain")); string(saved) != text ||
		a.message != "Saved to "+filepath.Join(dir, "plain")+", without the data of 2 image(s) that could not be read" {
		t.Fatalf("saved %q with message %q", saved, a.message)
	}
	if err = kitty.GrantImageReadToken(bytes.Repeat([]byte{0xfe}, 32)); err != nil {
		t.Fatal(err)
	}
	for _, p := range apc_payloads(replies.String()) {
		if err = a.on_escape_code(loop.APC, []byte(p)); err != nil {
			t.Fatal(err)
		}
	}
	replies.Reset()
	path := filepath.Join(dir, "saved")
	if err = a.save(path); err != nil {
		t.Fatal(err)
	}
	// the data of the images is read one at a time, in the order of their ids
	if d := cmp.Diff([]string{"a=r,i=7"}, term.reads); d != "" {
		t.Fatal(d)
	}
	if a.saving == nil || a.message != "Saving to "+path {
		t.Fatalf("not waiting for the data of the images: %q", a.message)
	}
	for term.read_commands != "" {
		cmds := term.read_commands
		term.read_commands = ""
		kp.Parse([]byte(cmds))
		for _, p := range apc_payloads(replies.String()) {
			if err = a.on_escape_code(loop.APC, []byte(p)); err != nil {
				t.Fatal(err)
			}
		}
		replies.Reset()
	}
	if d := cmp.Diff([]string{"a=r,i=7", "a=r,i=8"}, term.reads); d != "" {
		t.Fatal(d)
	}
	if a.saving != nil || a.message != "Saved to "+path+", without the data of 1 image(s) that could not be read" {
		t.Fatalf("message: %q", a.message)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("the file is readable by others: %v %v", st, err)
	}
	if !bytes.HasSuffix(saved, []byte(text)) {
		t.Fatalf("the input is not at the end of the file")
	}
	// the file, written to a terminal, shows the image
	images := vt.NewImages()
	var placed []vt.PlacedImage
	vt.NewParser(&graphics_catcher_with_payload{f: func(c *vt.GraphicsCommand, payload []byte) {
		if p, ok := images.Handle(c, payload); ok {
			placed = append(placed, p)
		}
	}}).Parse(saved)
	if len(placed) != 1 || placed[0].Cmd.Id != 7 {
		t.Fatalf("placed: %v", placed)
	}
	if data, _, w, h, ok := images.Pixels(placed[0].Image); !ok || w != 2000 || h != 2 || !bytes.Equal(data, pixels) {
		t.Fatalf("the image saved is not the one read: %dx%d %v", w, h, ok)
	}
	// files are not replaced
	a.image_read_token = nil
	if err = a.save(path); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(path); a.message != "Not saved, the file exists: "+path || !bytes.Equal(after, saved) {
		t.Fatalf("message: %q", a.message)
	}
}

type graphics_catcher_with_payload struct {
	vt.NoopHandler
	f func(*vt.GraphicsCommand, []byte)
}

func (h *graphics_catcher_with_payload) HandleGraphicsCommand(cmd *vt.GraphicsCommand, payload []byte) {
	h.f(cmd, payload)
}

// A save does not wait forever for the data of an image the terminal does not send
func TestSaveWithoutReply(t *testing.T) {
	s := NewSource()
	text := "a\x1b_Ga=p,q=2,C=1,i=7,p=0,x=0,y=0,w=2,h=2,c=0,r=0,X=0,Y=0,z=0\x1b\\\n"
	s.Feed([]byte(text))
	a := new_test_app(t, s, false)
	a.timers = &idle_timers{}
	term := new_sim_terminal(t, 10, 3)
	a.term = term
	a.image_read_token = []byte("token")
	path := filepath.Join(t.TempDir(), "saved")
	if err := a.save(path); err != nil {
		t.Fatal(err)
	}
	ps := a.saving
	if ps == nil || ps.reading != 7 {
		t.Fatalf("not reading the image: %v", ps)
	}
	// replies to other images and a timer of an earlier read change nothing
	if err := a.on_escape_code(loop.APC, []byte("Gi=8,s=2,v=2,f=24,m=0;AAAAAAAAAAAAAAAA")); err != nil {
		t.Fatal(err)
	}
	// as do chunks of the data of an earlier read that timed out
	if err := a.on_escape_code(loop.APC, []byte("Gi=7,m=0;AAAA")); err != nil || a.saving != ps || ps.data != nil {
		t.Fatalf("the save stopped: %v", err)
	}
	if err := a.image_read_timed_out(ps, 6); err != nil || a.saving != ps {
		t.Fatalf("the save stopped: %v", err)
	}
	if err := a.image_read_timed_out(ps, 7); err != nil {
		t.Fatal(err)
	}
	if saved, _ := os.ReadFile(path); a.saving != nil || string(saved) != text {
		t.Fatalf("saved %q with message %q", saved, a.message)
	}
	if a.message != "Saved to "+path+", without the data of 1 image(s) that could not be read" {
		t.Fatalf("message: %q", a.message)
	}
}
