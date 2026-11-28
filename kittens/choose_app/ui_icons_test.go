// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package choose_app

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/kovidgoyal/kitty/tools/tui/glyphs"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/utils"
)

func wait_for(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatalf("Timed out waiting for: %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestGlyphIcons(t *testing.T) {
	tdir := t.TempDir()
	const svg_start = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10">`
	good := write_test_file(t, filepath.Join(tdir, "good.svg"), svg_start+`<rect width="10" height="10" fill="red"/></svg>`)
	other := write_test_file(t, filepath.Join(tdir, "other.svg"), svg_start+`<rect width="5" height="5" fill="blue"/></svg>`)
	// Filters cannot be converted to glyphs, so the icon is rendered as a PNG
	unconvertible := write_test_file(t, filepath.Join(tdir, "filter.svg"), svg_start+`<filter id="f"/><rect width="10" height="10" filter="url(#f)"/></svg>`)
	lp, err := loop.New()
	if err != nil {
		t.Fatal(err)
	}
	renderer := NewIconRenderer(filepath.Join(tdir, "cache"))
	can_render := renderer.rsvg_convert != "" || renderer.magick != ""
	h := &Handler{lp: lp, tiles: default_tile_geometry, icon_renderer: renderer, screen_size: loop.ScreenSize{CellWidth: 10, CellHeight: 21}}
	d := &h.icon_display
	d.detection_done = true
	d.glyph_codepoints, d.glyph_sources, d.next_codepoint = map[string]rune{}, map[rune]string{}, glyphs.FirstCodepoint
	d.glyph_failed = utils.NewSet[string]()
	h.icon_loader.load(&XDGDirs{}, renderer, func() string { return "" }, 48, []string{good, other, unconvertible}, func() {})
	wait_for(t, "icons to load", func() bool {
		_, a := h.icon_loader.get(good)
		_, b := h.icon_loader.get(other)
		_, c := h.icon_loader.get(unconvertible)
		return a && b && (c || !can_render || len(h.icon_loader.Errors()) > 0)
	})
	if ii, _ := h.icon_loader.get(good); ii.glyph == nil || ii.path != "" || ii.source != good {
		t.Fatalf("SVG icon not converted to a glyph without rendering a PNG: %#v", ii)
	}
	if can_render {
		if ii, _ := h.icon_loader.get(unconvertible); ii.glyph != nil || ii.path == "" {
			t.Fatalf("Unconvertible icon not rendered as a PNG: %#v", ii)
		}
	}
	item_for := func(icon string) *item { return &item{entry: &DesktopEntry{Name: "x", Icon: icon}} }
	it := item_for(good)

	// Glyphs are used only when the terminal supports them
	if _, kind := h.icon_for(it); kind != no_icon {
		t.Fatalf("Glyph used without support for the glyph protocol: %v", kind)
	}
	if can_render {
		// A PNG is rendered instead
		wait_for(t, "PNG fallback", func() bool { _, kind := h.icon_for(it); return kind == image_icon })
	}
	d.glyphs_supported = true
	if _, kind := h.icon_for(it); kind != glyph_icon {
		t.Fatalf("Glyph not used with support for the glyph protocol: %v", kind)
	}
	d.running_in_tmux = true
	if _, kind := h.icon_for(it); kind == glyph_icon {
		t.Fatalf("Glyph used in tmux")
	}
	d.running_in_tmux = false

	// Glyphs are drawn as scaled text, roughly square, with registered codepoints
	if h.glyph_width() != 3 {
		t.Fatalf("Unexpected glyph width: %d", h.glyph_width())
	}
	glyph, width, left, is_placeholder, ok := h.scaled_icon_layout(it, 10)
	if !ok || is_placeholder || glyph != string(glyphs.FirstCodepoint) || width != 3 || left != 10+1+(h.tiles.content_width-9)/2 {
		t.Fatalf("Incorrect glyph layout: %#v %d %d %v %v", glyph, width, left, is_placeholder, ok)
	}
	if glyph, _, _, _, _ := h.scaled_icon_layout(it, 0); glyph != string(glyphs.FirstCodepoint) {
		t.Fatalf("Glyph registered again: %#v", glyph)
	}
	if glyph, _, _, _, _ := h.scaled_icon_layout(item_for(other), 0); glyph != string(glyphs.FirstCodepoint+1) {
		t.Fatalf("Incorrect codepoint for second glyph: %#v", glyph)
	}
	// Tiles too narrow for glyphs
	h.tiles = new_tile_geometry(7, 8)
	if h.glyph_width() != 0 {
		t.Fatalf("Glyph laid out in a tile that is too narrow")
	}
	if _, kind := h.icon_for(it); kind == glyph_icon {
		t.Fatalf("Glyph used in a tile that is too narrow")
	}
	h.tiles = default_tile_geometry

	// Codepoints are reused when all of them are used
	d.next_codepoint = glyphs.LastCodepoint
	ii, _ := h.icon_loader.get(good)
	ii.source = "x.svg"
	if cp := d.GlyphCodepoint(lp, ii); cp != glyphs.LastCodepoint {
		t.Fatalf("Unexpected codepoint: %x", cp)
	}
	ii.source = "y.svg"
	if cp := d.GlyphCodepoint(lp, ii); cp != glyphs.FirstCodepoint {
		t.Fatalf("Codepoints not reused: %x", cp)
	}
	if _, found := d.glyph_codepoints[good]; found {
		t.Fatalf("Codepoint of reused glyph not forgotten")
	}

	// Registration failures make the icon be drawn as a PNG
	cp := d.GlyphCodepoint(lp, icon_info{glyph: &glyphs.Glyph{}, source: other})
	if handled, _ := d.HandleGlyphReply([]byte("Gi=1;OK")); handled {
		t.Fatalf("Graphics protocol reply handled as a glyph protocol reply")
	}
	if handled, redraw := d.HandleGlyphReply([]byte(glyph_failure_reply(cp))); !handled || !redraw {
		t.Fatalf("Registration failure not handled")
	}
	if _, kind := h.icon_for(item_for(other)); kind == glyph_icon {
		t.Fatalf("Glyph used after its registration failed")
	}
	if can_render {
		// The PNG is rendered in the background
		wait_for(t, "PNG after registration failure", func() bool { _, kind := h.icon_for(item_for(other)); return kind == image_icon })
	}
	if handled, redraw := d.HandleGlyphReply([]byte(glyph_failure_reply(cp))); !handled || redraw {
		t.Fatalf("Redraw for failure of unknown codepoint")
	}

	// The reply to the support query is used only before detection is done
	d.glyphs_supported = false
	if handled, _ := d.HandleGlyphReply([]byte("25a1;s;fmt=vg")); !handled || d.glyphs_supported {
		t.Fatalf("Support reply after detection changed support")
	}
	d.detection_done = false
	if handled, _ := d.HandleGlyphReply([]byte("25a1;s;fmt=vg")); !handled || !d.glyphs_supported {
		t.Fatalf("Support reply not handled")
	}

	// Finalizing clears the registrations
	d.Finalize(lp)
	if len(d.glyph_codepoints) != 0 || len(d.glyph_sources) != 0 {
		t.Fatalf("Glyphs not cleared")
	}
}

func glyph_failure_reply(cp rune) string {
	return fmt.Sprintf("25a1;r;cp=%x;status=1;reason=no_space", cp)
}
