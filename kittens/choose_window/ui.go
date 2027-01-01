// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package choose_window

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/kovidgoyal/kitty/tools/config"
	"github.com/kovidgoyal/kitty/tools/fzf"
	"github.com/kovidgoyal/kitty/tools/tui"
	"github.com/kovidgoyal/kitty/tools/tui/graphics"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/tui/readline"
	"github.com/kovidgoyal/kitty/tools/tui/scrolling"
	"github.com/kovidgoyal/kitty/tools/tui/tile_grid"
	"github.com/kovidgoyal/kitty/tools/utils"
	"github.com/kovidgoyal/kitty/tools/wcswidth"
)

const (
	footer_height = 2 // the details of the current item and the shortcuts

	accent_style        = "fg=cyan"
	match_style         = "fg=green"
	current_title_style = "fg=intense-white bold"
	section_style       = "fg=blue bold"
	dim_style           = "dim"

	grid_region_id       = 1
	grid_lines_per_click = 3
	// Does not clash with the ids of the thumbnails, which are small
	scroll_thumb_image_id = 1 << 30
)

type Handler struct {
	lp    *loop.Loop
	conf  *Config
	input *InputData

	matches   []match
	current   int // index into matches
	query     string
	search_rl *readline.Readline
	matcher   *fzf.FuzzyMatcher

	screen_size          loop.ScreenSize
	grid                 tile_grid.Grid
	tiles                tile_geometry
	want_current_visible bool
	shortcut_tracker     config.ShortcutTracker
	// The pane in a thumbnail under the mouse
	hovered_pane *Pane
	// The thumbnails placed on the screen, and those placed by the current render
	placed, placing *utils.Set[uint32]
	paint_err       error

	// Sent to kitty, the id of the chosen tab or window
	result map[string]uint64
}

func new_handler(lp *loop.Loop, conf *Config, input *InputData) *Handler {
	h := &Handler{
		lp: lp, conf: conf, input: input, matcher: fzf.NewFuzzyMatcher(fzf.DEFAULT_SCHEME),
		search_rl: readline.New(lp, readline.RlInit{DontMarkPrompts: true}),
		placed:    utils.NewSet[uint32](), placing: utils.NewSet[uint32](),
	}
	for i := range input.Items {
		h.matches = append(h.matches, match{Item: &input.Items[i]})
	}
	h.current = max(0, min(input.Preselect, len(h.matches)-1))
	h.want_current_visible = true
	h.grid = tile_grid.Grid{
		Scroller:  scrolling.Scroller{Id: grid_region_id, Paint: h.paint_grid_line},
		Indicator: scrolling.Indicator{TrackStyle: "\x1b[2m", Thumb: graphics.NewScrollThumb(scroll_thumb_image_id)}, LinesPerClick: grid_lines_per_click,
	}
	// This kitten is run only by kitty itself, which supports these
	h.grid.Scroller.SetSupported()
	h.grid.Indicator.Thumb.Supported = true
	return h
}

// Navigation {{{

func (h *Handler) set_query(q string) error {
	if q == h.query {
		return nil
	}
	matches, err := find_matches(h.input.Items, q, h.matcher)
	if err != nil {
		return err
	}
	h.query, h.matches = q, matches
	h.current = 0
	if q == "" {
		h.current = max(0, min(h.input.Preselect, len(h.matches)-1))
	}
	h.hovered_pane = nil
	h.grid.Scroller.SetPosition(0)
	h.want_current_visible = true
	return nil
}

func (h *Handler) grid_height() int {
	return max(0, int(h.screen_size.HeightCells)-tui.LargeInputFrameHeight-footer_height)
}

// thumbnail_aspect is the width of the thumbnails divided by their height, when measured in cells
func (h *Handler) thumbnail_aspect() float64 {
	width, height := 0, 0
	for _, it := range h.input.Items {
		// The widest shape, others are centered in their tiles
		if it.ImageId != 0 && it.Width > 0 && it.Height > 0 && (height == 0 || it.Width*height > width*it.Height) {
			width, height = it.Width, it.Height
		}
	}
	if height == 0 {
		width, height = 16, 9
	}
	return float64(width) / float64(height) * float64(max(1, h.screen_size.CellHeight)) / float64(max(1, h.screen_size.CellWidth))
}

func (h *Handler) layout() {
	sections := grid_sections(h.input.Sections)
	if h.query != "" {
		// The size of the tiles does not change when searching
		sections = []tile_grid.Section{{Count: len(h.matches)}}
	}
	h.grid.SetRows(tile_grid.Layout(h.tiles.ncols, h.tiles.height(), sections...))
	h.grid.SetGeometry(tui.LargeInputFrameHeight, h.grid_height(), h.tiles.ncols, h.tiles.width(), h.screen_size)
}

func (h *Handler) move(how string) {
	if len(h.matches) == 0 {
		h.lp.Beep()
		return
	}
	page := max(1, h.grid_height()/h.tiles.height())
	switch how {
	case "first":
		h.current = 0
	case "last":
		h.current = len(h.matches) - 1
	case "up":
		h.current = tile_grid.MoveVertically(h.grid.Rows, h.current, -1)
	case "down":
		h.current = tile_grid.MoveVertically(h.grid.Rows, h.current, 1)
	case "page_up":
		h.current = tile_grid.MoveVertically(h.grid.Rows, h.current, -page)
	case "page_down":
		h.current = tile_grid.MoveVertically(h.grid.Rows, h.current, page)
	default:
		n, err := strconv.Atoi(how)
		if err != nil {
			h.lp.Beep()
			return
		}
		// Wraps around, so that repeatedly pressing a key goes over all items
		h.current = ((h.current+n)%len(h.matches) + len(h.matches)) % len(h.matches)
	}
	h.want_current_visible = true
}

func (h *Handler) choose(kind string, id uint64) {
	h.result = map[string]uint64{kind: id}
	h.lp.Quit(0)
}

func (h *Handler) dispatch_action(name, args string) error {
	switch name {
	case "quit":
		h.lp.Quit(1)
		return nil
	case "accept":
		if h.current < len(h.matches) {
			h.choose(h.input.Kind, h.matches[h.current].Id)
		} else {
			h.lp.Beep()
		}
		return nil
	case "next":
		h.move(args)
	default:
		h.lp.Beep()
		return nil
	}
	return h.draw_screen()
}

// pane_at returns the item displayed at the specified zero based cell, or -1, and the window in its thumbnail, if any
func (h *Handler) pane_at(x, y int) (int, *Pane) {
	idx, tile_x, tile_y := h.grid.TileAt(x, y)
	if idx < 0 || idx >= len(h.matches) {
		return -1, nil
	}
	return idx, h.matches[idx].pane_at(tile_x-1, tile_y-1, h.tiles, int(h.screen_size.CellWidth), int(h.screen_size.CellHeight))
}

// }}}

// Event handlers {{{

func (h *Handler) set_screen_size(sz loop.ScreenSize) {
	h.screen_size = sz
	h.tiles = choose_tile_geometry(grid_sections(h.input.Sections), tile_grid.AvailableWidth(int(sz.WidthCells)), h.grid_height(), h.thumbnail_aspect())
	// Enough for a row of tiles, so that it is restored when changing the direction of scrolling
	h.grid.Scroller.Capacity = uint32(h.tiles.height() + 1)
}

func (h *Handler) OnInitialize() (string, error) {
	sz, err := h.lp.ScreenSize()
	if err != nil {
		return "", err
	}
	h.set_screen_size(sz)
	h.lp.AllowLineWrapping(false)
	h.lp.SetCursorShape(loop.BAR_CURSOR, true)
	h.lp.StartBracketedPaste()
	h.lp.SetWindowTitle(utils.IfElse(h.input.Kind == "tab", "Select a tab", "Select a window"))
	// kitty adds the thumbnails to this window when it gets this, so it must be before they are drawn
	h.lp.SendOverlayReady()
	return "", h.draw_screen()
}

func (h *Handler) OnResize(_, new_size loop.ScreenSize) error {
	h.set_screen_size(new_size)
	h.search_rl.ClearCachedScreenSize()
	h.hovered_pane = nil
	// The terminal removes smooth scroll regions when it is resized
	h.grid.Scroller.Invalidate()
	h.want_current_visible = true
	return h.draw_screen()
}

func (h *Handler) OnKeyEvent(ev *loop.KeyEvent) error {
	if ac := h.shortcut_tracker.Match(ev, h.conf.KeyboardShortcuts); ac != nil {
		ev.Handled = true
		return h.dispatch_action(ac.Name, ac.Args)
	}
	if err := h.search_rl.OnKeyEvent(ev); err != nil {
		return err
	}
	return h.query_edited()
}

func (h *Handler) OnText(text string, from_key_event, in_bracketed_paste bool) error {
	if err := h.search_rl.OnText(text, from_key_event, in_bracketed_paste); err != nil || in_bracketed_paste {
		return err
	}
	return h.query_edited()
}

func (h *Handler) query_edited() error {
	if err := h.set_query(h.search_rl.AllText()); err != nil {
		return err
	}
	return h.draw_screen()
}

func (h *Handler) OnMouseEvent(ev *loop.MouseEvent) error {
	// Scrolling and drawing the lines that move into the grid must be done in a single atomic update
	h.lp.StartAtomicUpdate()
	defer h.lp.EndAtomicUpdate()
	h.paint_err = nil
	// keep the cursor in the search bar
	h.lp.SaveCursorPosition()
	defer h.lp.RestoreCursorPosition()
	consumed := h.grid.HandleMouse(h.lp, ev)
	if h.paint_err != nil {
		return h.paint_err
	}
	h.grid.UpdatePointerShape(h.lp, ev.Cell.X, ev.Cell.Y)
	if !h.grid.Contains(ev.Cell.X, ev.Cell.Y) {
		h.lp.ClearPointerShapes()
	}
	idx, pane := h.pane_at(ev.Cell.X, ev.Cell.Y)
	if pane != h.hovered_pane {
		h.hovered_pane = pane
		h.draw_footer()
	}
	if !consumed && idx > -1 && ev.Event_type == loop.MOUSE_CLICK && ev.Buttons&loop.LEFT_MOUSE_BUTTON != 0 {
		if pane != nil {
			h.choose("window", pane.Id)
		} else {
			h.choose(h.input.Kind, h.matches[idx].Id)
		}
	}
	return nil
}

// }}}

// Drawing {{{

func (h *Handler) styled(style, text string) string { return h.lp.SprintStyled(style, text) }

// sanitize removes control characters from text that comes from programs
func sanitize(text string) string {
	return strings.Map(func(r rune) rune {
		if r < 32 || r == 127 || (r >= 0x80 && r < 0xa0) {
			return ' '
		}
		return r
	}, text)
}

func truncate(text string, width int) (string, int) {
	if w := wcswidth.Stringwidth(text); w <= width {
		return text, w
	}
	ans, w := wcswidth.TruncateToVisualLengthWithWidth(text, width-1)
	return ans + "…", w + 1
}

func (h *Handler) draw_screen() error {
	lp := h.lp
	lp.StartAtomicUpdate()
	defer lp.EndAtomicUpdate()
	lp.ClearScreenButNotGraphics()
	h.paint_err = nil
	h.placing.Clear()
	h.layout()
	if h.grid_height() > 0 {
		h.grid.Scroller.Draw(lp)
		if h.want_current_visible {
			h.want_current_visible = false
			h.grid.EnsureVisible(lp, h.current)
		}
		if len(h.matches) == 0 {
			lp.MoveCursorTo(3, h.grid.Scroller.Top()+2)
			lp.QueueWriteString(fmt.Sprintf("No matching %ss", h.input.Kind))
		}
	}
	if h.paint_err != nil {
		return h.paint_err
	}
	// Remove the thumbnails that are no longer shown
	for id := range h.placed.Iterable() {
		if !h.placing.Has(id) {
			gc := graphics.GraphicsCommand{}
			gc.SetAction(graphics.GRT_action_delete).SetDelete(graphics.GRT_delete_by_id).SetImageId(id).SetQuiet(graphics.GRT_quiet_silent)
			if err := gc.WriteWithPayloadToLoop(lp, nil); err != nil {
				return err
			}
		}
	}
	h.placed, h.placing = h.placing, h.placed
	h.grid.DrawIndicator(lp)
	h.draw_footer()
	// drawn last so that the cursor ends up in it
	h.draw_search_bar()
	return nil
}

func (h *Handler) draw_search_bar() {
	width := int(h.screen_size.WidthCells)
	if width < 8 {
		return
	}
	tui.DrawFrame(h.lp, 0, 0, width, tui.LargeInputFrameHeight, "")
	h.lp.MoveCursorTo(3, 2)
	// Even when empty this draws a scaled space, so that the cursor is large
	tui.DrawLargeInput(h.lp, h.search_rl.TextBeforeCursor(), h.search_rl.TextAfterCursor(), width-4)
	if h.query == "" {
		h.lp.MoveCursorTo(5, 2)
		pre, post, _ := strings.Cut(h.styled(dim_style, " "), " ")
		h.lp.QueueWriteString(pre)
		if hint := fmt.Sprintf("Search %d %s%s", len(h.input.Items), h.input.Kind, utils.IfElse(len(h.input.Items) == 1, "", "s")); 2*wcswidth.Stringwidth(hint) < width-6 {
			h.lp.DrawSizedText(hint, loop.SizedText{Scale: 2})
		}
		h.lp.QueueWriteString(post)
		h.lp.MoveCursorTo(3, 2)
	}
}

// place_thumbnail draws the thumbnail in the box whose top left is the
// specified zero based cell, without the first skip_rows rows of the box
func (h *Handler) place_thumbnail(it *Item, x, y, skip_rows int) error {
	gc := graphics.GraphicsCommand{}
	gc.SetAction(graphics.GRT_action_display).SetImageId(it.ImageId).SetPlacementId(1).SetCursorMovement(graphics.GRT_cursor_static).SetQuiet(graphics.GRT_quiet_silent)
	dx, dy := gc.FitInBox(it.Width, it.Height, h.tiles.thumb_width, h.tiles.thumb_rows, skip_rows, int(h.screen_size.CellWidth), int(h.screen_size.CellHeight))
	h.lp.MoveCursorTo(x+dx+1, y+dy+1)
	h.placing.Add(it.ImageId)
	// They are also placed between renders, when scrolling
	h.placed.Add(it.ImageId)
	return gc.WriteWithPayloadToLoop(h.lp, nil)
}

func (h *Handler) render_title(m match, is_current bool) (string, int) {
	title, width := truncate(sanitize(m.Title), h.tiles.thumb_width)
	base := utils.IfElse(is_current, current_title_style, "")
	if len(m.positions) == 0 {
		return utils.IfElse(is_current, h.styled(base, title), title), width
	}
	matched := utils.NewSetWithItems(m.positions...)
	var b strings.Builder
	num_runes := len([]rune(m.Title))
	for i, r := range []rune(title) {
		style := base
		if matched.Has(i) && i < num_runes && r != '…' {
			style = match_style + utils.IfElse(is_current, " bold", "")
		}
		if style == "" {
			b.WriteRune(r)
		} else {
			b.WriteString(h.styled(style, string(r)))
		}
	}
	return b.String(), width
}

// draw_tile_line draws line k of the tile of the specified item, in the zero
// based row y of the screen, which is the specified row of the grid area
func (h *Handler) draw_tile_line(idx, x, y, k, row int) {
	lp, t, m := h.lp, h.tiles, h.matches[idx]
	is_current := idx == h.current
	tui.DrawFrameLine(lp, x, y, t.width(), t.height(), k, utils.IfElse(is_current, accent_style, dim_style))
	centered := func(text string, width int) {
		lp.MoveCursorTo(x+2+max(0, t.thumb_width-width)/2, y+1)
		lp.QueueWriteString(text)
	}
	switch line := k - 1; {
	case line < 0:
	case line < t.thumb_rows:
		if m.ImageId == 0 || m.Width < 1 || m.Height < 1 {
			if line == t.thumb_rows/2 {
				text, width := truncate("No preview", t.thumb_width)
				centered(h.styled(dim_style, text), width)
			}
		} else if line == 0 || row == 0 {
			// Placed from its first line, the terminal clips it to the grid and
			// reveals the rest as it is scrolled. When its first line is above
			// the grid, the part of it below is placed from the first row.
			// Placing it again replaces it, as the same placement id is used.
			if err := h.place_thumbnail(m.Item, x+1, y-line, line); err != nil && h.paint_err == nil {
				h.paint_err = err
			}
		}
	case line == t.thumb_rows:
		centered(h.render_title(m, is_current))
	case line == t.thumb_rows+1:
		text, width := truncate(sanitize(m.Subtitle), t.thumb_width)
		centered(h.styled(dim_style, text), width)
	}
}

// paint_grid_line draws the specified line of the grid in the specified row of
// the grid area, called by the scroller
func (h *Handler) paint_grid_line(row, line int) {
	lp := h.lp
	y := h.grid.Scroller.Top() + row
	// Erase the row, except for the scroll indicator, outside the scroll region
	lp.MoveCursorTo(h.grid.Scroller.Left()+1, y+1)
	lp.QueueWriteString(fmt.Sprintf("\x1b[m\x1b[%dX", h.grid.Scroller.Width()))
	r, k := h.grid.RowAt(line)
	if r < 0 {
		return
	}
	if gr := h.grid.Rows[r]; gr.IsHeader() {
		lp.MoveCursorTo(3, y+1)
		text, _ := truncate(sanitize(gr.Header), h.grid.Scroller.Width()-4)
		lp.QueueWriteString(h.styled(section_style, text))
	} else {
		for c, idx := range gr.Items {
			h.draw_tile_line(idx, h.grid.Left+c*h.tiles.width(), y, k, row)
		}
	}
}

func (h *Handler) draw_footer() {
	lp := h.lp
	width := int(h.screen_size.WidthCells) - 2
	y := int(h.screen_size.HeightCells) - footer_height + 1
	if y < 1 || width < 1 {
		return
	}
	line := ""
	if h.hovered_pane != nil {
		line = h.styled(accent_style, "Click to go to: ") + h.styled("bold", sanitize(h.hovered_pane.Title))
	} else if h.current < len(h.matches) {
		m := h.matches[h.current]
		parts := []string{h.styled("bold", sanitize(m.Title))}
		for _, d := range m.Details {
			parts = append(parts, h.styled(dim_style, sanitize(d)))
		}
		line = strings.Join(parts, " · ")
	}
	lp.MoveCursorTo(1, y)
	lp.QueueWriteString("\x1b[m\x1b[2K")
	lp.MoveCursorTo(2, y)
	lp.QueueWriteString(wcswidth.TruncateToVisualLength(line, width) + "\x1b[m")
	hints := make([]string, 0, 2)
	for _, x := range [][2]string{{"accept", "switch to " + h.input.Kind}, {"quit", "cancel"}} {
		if sc := h.shortcut_for(x[0]); sc != "" {
			hints = append(hints, h.styled(accent_style, sc)+" "+x[1])
		}
	}
	lp.MoveCursorTo(2, y+1)
	lp.QueueWriteString(wcswidth.TruncateToVisualLength(strings.Join(hints, "  "), width) + "\x1b[m")
}

// shortcut_for returns the shortest key bound to the specified action
func (h *Handler) shortcut_for(action string) (ans string) {
	for _, ac := range h.conf.KeyboardShortcuts {
		if ac.Name == action && len(ac.Normalized_keys) > 0 {
			if q := strings.Join(ac.Normalized_keys, " "); ans == "" || len(q) < len(ans) {
				ans = q
			}
		}
	}
	return
}

// }}}
