package vt

// The graphics protocol on the screen, matches the parts of screen.c that call the graphics manager.

// The most lines of history that are scrolled in blank when an image that is taller than the screen is placed,
// matches MAX_BLANK_LINES_SCROLLED_PAST_IMAGE in screen.c
const max_blank_lines_scrolled_past_image = 10000

// The size of a cell in pixels for the graphics manager. A size of zero, which is the default if the size is not
// known, is treated as one.
func (self *Screen) cell_pixel_size() cell_pixel_size {
	return cell_pixel_size{width: uint32(max(1, self.CellWidth)), height: uint32(max(1, self.CellHeight))}
}

// Change the size of a cell in pixels, the placements of images are resized to fit. Matches screen_rescale_images()
func (self *Screen) SetCellSize(width, height uint) {
	self.CellWidth, self.CellHeight = width, height
	cell := self.cell_pixel_size()
	self.main_grman.remove_all_cell_images()
	self.alt_grman.remove_all_cell_images()
	self.main_grman.rescale(cell)
	self.alt_grman.rescale(cell)
}

// Move the placements as the lines in [top, bottom] scroll. Matches INDEX_GRAPHICS in screen.c
func (self *Screen) index_graphics(amt int32, scroll_history bool, top, bottom uint) {
	if !self.grman.has_any_images() {
		return
	}
	limit := int32(0)
	if self.IsMainLineBuf() {
		limit = -int32(self.historybuf.Ynum())
	}
	self.grman.scroll_images(&scroll_data{
		amt: amt, scroll_history: scroll_history, limit: limit, margin_top: top, margin_bottom: bottom,
		has_margins: self.margin_top != 0 || self.margin_bottom != self.lines-1,
	}, self.cell_pixel_size())
}

// Scroll the screen up by count lines after an image taller than the available space has been placed. Unlike
// Scroll() this does not stop after the scroll region is blank, as images (and the text above them in the history)
// must move by the full amount to end up above the cursor. Matches scroll_past_image()
func (self *Screen) scroll_past_image(count uint) {
	top, bottom := self.margin_top, self.margin_bottom
	add_to_history := self.adds_to_history()
	n := min(count, self.lines)
	count -= n
	self.Scroll(n)
	if count == 0 {
		return
	}
	// The scroll region is now blank so further scrolling only adds blank lines
	// to the history and moves images. Bound the number of blank lines as the
	// row count of an image is controlled by the client and the history can be
	// unlimited in size. Anything further up is gone anyway.
	if add_to_history {
		n = min(count, min(self.historybuf.Ynum(), max_blank_lines_scrolled_past_image))
		count -= n
		for ; n > 0; n-- {
			self.index_up(top, bottom, true)
		}
	}
	if count != 0 {
		self.index_graphics(-int32(min(count, uint(1<<31-1)/2)), add_to_history, top, bottom)
	}
}

// Whether the t=f, t=t and t=s transmission media are blocked because loading images with them failed too often, which
// is how a program searches for files. Matches unverified_image_media_blocked() in screen.c
func (self *Screen) UnverifiedImageMediaBlocked() bool { return self.grman.unverified_limit.blocked }

// Allow the t=f, t=t and t=s transmission media again and forget the failures so far. Only for when the user resets the
// terminal, never for programs. Matches allow_unverified_image_media() in screen.c
func (self *Screen) AllowUnverifiedImageMedia() {
	*self.grman.unverified_limit = unverified_media_limit{}
}

// Handle a graphics command, writing the reply, if any, to Output. Matches screen_handle_graphics_command()
func (self *Screen) HandleGraphicsCommand(cmd *GraphicsCommand, payload []byte) {
	x, y := self.Cursor.X, self.Cursor.Y
	grman := self.grman
	if cmd.Handle_verb == 'f' || cmd.Handle_verb == 'F' {
		// the payload is the data, t is what the program used
		c := *cmd
		c.Original_medium, c.Transmission_type = cmd.Transmission_type, 0
		cmd = &c
	} else if cmd.Handle_verb == 'x' {
		// Restoring that the unverified media are blocked, see WriteState(). There is no command to unblock them, only
		// the user can.
		grman.unverified_limit.blocked = true
		return
	} else if cmd.Handle_verb != 0 {
		// the image of a handle can be on the screen that is not in use
		if cmd.Handle_verb != 'n' && cmd.Handle_verb != 'u' && cmd.Handle_verb != 'b' && grman.img_by_handle(cmd.Image_handle) == nil {
			if grman == self.main_grman {
				grman = self.alt_grman
			} else {
				grman = self.main_grman
			}
		}
		if grman.handle_private_command(cmd, payload) {
			self.IsDirty = true
		}
		return
	}
	response, is_dirty := grman.handle_command(cmd, payload, &self.Cursor, self.cell_pixel_size())
	if is_dirty {
		self.IsDirty = true
	}
	if response != "" {
		self.write_escape_code("\x1b_" + response + "\x1b\\")
	}
	if data := grman.read_reply; data != "" {
		grman.read_reply = ""
		self.write_escape_code(data)
	}
	if x != self.Cursor.X || y != self.Cursor.Y {
		in_margins := self.cursor_within_margins()
		if self.Cursor.X >= self.columns {
			self.Cursor.X = 0
			self.Cursor.Y++
		}
		// As for line feeds, nothing is scrolled when starting below the scroll region
		if y <= self.margin_bottom && self.Cursor.Y > self.margin_bottom {
			self.scroll_past_image(self.Cursor.Y - self.margin_bottom)
		}
		self.ensure_bounds(false, in_margins)
	}
	if cmd.Unicode_placement != 0 {
		// the placeholders are drawn again for virtual placements that are added or changed
		self.dirty_line_graphics(0, self.lines, self.IsMainLineBuf())
		self.ssr_dirty_overflow_line_graphics()
	}
}
