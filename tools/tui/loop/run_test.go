package loop

import (
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/kovidgoyal/kitty/tools/tty"
)

func TestZeroScreenSize(t *testing.T) {
	lp := Loop{}
	if err := lp.handle_csi([]byte("48;0;0;0;0t")); err != nil {
		t.Fatal(err)
	}
	if err := lp.handle_csi([]byte("48;24;0;480;0t")); err != nil {
		t.Fatal(err)
	}
	s := lp.screen_size
	if s.WidthCells != 0 || s.CellWidth != 0 || s.HeightCells != 24 || s.CellHeight != 20 {
		t.Fatalf("unexpected screen size: %#v", s)
	}
}

func TestSIGWINCH(t *testing.T) {
	master, slave, err := tty.OpenPty()
	if err != nil {
		t.Skip(err)
	}
	defer unix.Close(master)
	defer slave.Close()
	if err = unix.IoctlSetWinsize(master, unix.TIOCSWINSZ, &unix.Winsize{Row: 24, Col: 100}); err != nil {
		t.Fatal(err)
	}
	lp := Loop{screen_size: ScreenSize{WidthCells: 80}}
	if lp.controlling_term, err = tty.OpenTerm(slave.Name()); err != nil {
		t.Fatal(err)
	}
	defer lp.controlling_term.Close()
	var from, to uint
	lp.OnResize = func(old_size, new_size ScreenSize) error {
		from, to = old_size.WidthCells, new_size.WidthCells
		return nil
	}
	if err = lp.on_SIGWINCH(); err != nil || from != 80 || to != 100 {
		t.Fatalf("resized from %d to %d not 80 to 100, error: %v", from, to, err)
	}
}

func TestMalformedResizeReport(t *testing.T) {
	lp := Loop{}
	for _, csi := range []string{"t", "1t", "48t", "48;t", "8;24;80;0;0t", "48;-1;80;0;0t", "48;a;b;c;dt"} {
		if err := lp.handle_csi([]byte(csi)); err != nil {
			t.Fatalf("unexpected error for %#v: %s", csi, err)
		}
		if lp.seen_inband_resize {
			t.Fatalf("malformed resize report %#v was accepted", csi)
		}
	}
	if err := lp.handle_csi([]byte("48;24;80;480;800;1t")); err != nil {
		t.Fatal(err)
	}
	s := lp.screen_size
	if s.HeightCells != 24 || s.WidthCells != 80 || s.HeightPx != 480 || s.WidthPx != 800 {
		t.Fatalf("unexpected screen size: %#v", s)
	}
}

// Query responses may arrive between the chunks of a chunked transfer and
// must neither be treated as a chunk nor disturb the transfer
func TestDnDQueryDuringChunkedTransfer(t *testing.T) {
	lp := &Loop{}
	var received []DndCommand
	lp.OnDnDData = func(cmd DndCommand) error {
		cmd.Payload = append([]byte(nil), cmd.Payload...)
		received = append(received, cmd)
		return nil
	}
	for _, data := range []string{"t=r:x=2:X=1:T=2:m=1;abc", "t=q:m=0;T=1", "m=0;def"} {
		if err := lp.handle_dnd([]byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	if len(received) != 3 {
		t.Fatalf("expected 3 commands got: %#v", received)
	}
	if q := received[1]; q.Type != 'q' || string(q.Payload) != "T=1" {
		t.Fatalf("unexpected query response: %#v", q)
	}
	if c := received[2]; c.Type != 'r' || c.X != 2 || c.Xp != 1 || c.SymlinkTargetType != 2 || c.Has_more || string(c.Payload) != "def" {
		t.Fatalf("unexpected final chunk: %#v", c)
	}
}

func TestChangeMouseTrackingMode(t *testing.T) {
	lp := Loop{}
	lp.MouseTrackingMode(BUTTONS_AND_DRAG_MOUSE_TRACKING)
	written := func() (ans string) {
		for _, w := range lp.pending_writes {
			ans += w.str + string(w.bytes)
		}
		lp.pending_writes = nil
		return
	}
	lp.ChangeMouseTrackingMode(BUTTONS_AND_DRAG_MOUSE_TRACKING)
	if w := written(); w != "" {
		t.Fatalf("the same mode written: %q", w)
	}
	// the other modes are reset, and the new one is used when the loop resumes
	lp.ChangeMouseTrackingMode(FULL_MOUSE_TRACKING)
	if w, want := written(), "\x1b[?1000l\x1b[?1002l\x1b[?1003l\x1b[?1016h\x1b[?1003h"; w != want {
		t.Fatalf("written: %q not %q", w, want)
	}
	if s := lp.terminal_options.SetStateEscapeCodes(); !strings.Contains(s, "\x1b[?1003h") || strings.Contains(s, "\x1b[?1002h") {
		t.Fatalf("the state of the loop: %q", s)
	}
}
