/*
 * resize.c
 * Copyright (C) 2024 Kovid Goyal <kovid at kovidgoyal.net>
 *
 * Distributed under terms of the GPL3 license.
 */

#include "resize.h"
#include "lineops.h"

#define NAME bg_freq_map
#define KEY_TY uint32_t
#define VAL_TY uint32_t
#define HASH_FN vt_hash_integer
#define CMPR_FN vt_cmpr_integer
#include "kitty-verstable.h"

typedef struct Rewrap {
    struct {
        LineBuf *lb;
        HistoryBuf *hb;
        index_type x, y, hb_count;
        Line line, scratch_line;
    } src, dest;
    ANSIBuf *as_ansi_buf;
    TrackCursor *cursors;
    LineBuf *sb;

    index_type num_content_lines_before, src_x_limit;
    bool prev_src_line_ended_with_wrap, current_src_line_has_multline_cells, current_dest_line_has_multiline_cells;
    bool dest_line_from_linebuf, src_is_in_linebuf;
    bool consume_src_hb;
    // the src line continues the dest row and has a bidi record, which the row takes when it has none once a cell of the
    // continuation is copied onto it
    bool join_bidi_record;
    // The number of the dest row being written, counting from the first row written, none is when it is -1
    int64_t dest_row;
    struct {
        TrackedPosition *items;
        // Those before next have been placed, with rows numbered as dest_row
        // is, those from next to limit are in the src row being copied
        size_t count, next, limit;
    } positions;
    // The placeholder in the src cell before (x, y), see make_placeholder_explicit()
    struct {
        index_type x, y;
        ImagePlaceholder p;
    } placeholder;
    // Just past the last cells copied from a src row with placeholders, see cells_copied()
    struct {
        index_type src_x, src_y, dest_x;
        int64_t dest_row;
    } copied;
    // see ResizeResult
    uint64_t dest_hb_num_pushed_from_history;
    index_type dest_hb_history_x;
    bool dest_hb_boundary_known;

} Rewrap;

static void
setup_line(TextCache *tc, index_type xnum, Line *l) {
    l->text_cache = tc;
    l->xnum = xnum;
}

#define src_xnum (r->src.lb->xnum)
#define dest_xnum (r->dest.lb->xnum)

static void
exclude_empty_lines_at_bottom(Rewrap *r) {
    index_type first, i;
    bool is_empty = true;
    // Find the first line that contains some content
#define self (r->src.lb)
    first = self->ynum;
    do {
        first--;
        CPUCell *cells = linebuf_cpu_cells_for_line(self, first);
        for (i = 0; i < self->xnum; i++) {
            if (cells[i].ch_or_idx || cells[i].ch_is_idx) {
                is_empty = false;
                break;
            }
        }
    } while (is_empty && first > 0);
    if (!is_empty) r->num_content_lines_before = first + 1;
#undef self
}

static void
init_src_line_basic(Rewrap *r, index_type y, Line *dest, bool update_state) {
    if (r->src_is_in_linebuf) {
        linebuf_init_line_at(r->src.lb, y - r->src.hb_count, dest);
    } else if (y >= r->src.hb_count) {
        if (update_state) {
            r->src_is_in_linebuf = true;
            // the lines of dest.hb written so far are from the history, the
            // last of them is continued with the text of the screen when the
            // newest line of the history continues on the screen
            if (r->dest.hb) {
                r->dest_hb_num_pushed_from_history = r->dest.hb->num_pushed;
                if (r->prev_src_line_ended_with_wrap && !r->dest_line_from_linebuf) r->dest_hb_history_x = r->dest.x;
            }
            r->dest_hb_boundary_known = true;
        }
        linebuf_init_line_at(r->src.lb, y - r->src.hb_count, dest);
    } else {
        // historybuf_init_line uses reverse indexing
        historybuf_init_line(r->src.hb, r->src.hb->count - y - 1, dest);
    }
}

static bool
trailing_blanks_are_padding(Rewrap *r, index_type num_blanks) {
    // Whether the blanks at the end of the current src line, which continues on
    // the next one, are part of the text, for example, the cursor was moved over
    // them to indent the text after them. Otherwise, they are there only because
    // the next char was too wide to fit in them, see keep_padding_before_wide_char().
    // The space next to multiline chars is always treated as left by them.
    if (r->current_src_line_has_multline_cells || r->src.y + 1 >= r->num_content_lines_before + r->src.hb_count) return false;
    init_src_line_basic(r, r->src.y + 1, &r->src.scratch_line, false);
    const CPUCell *cells = r->src.scratch_line.cpu_cells;
    if (cells[0].is_multicell) return !cells[0].y && mcd_x_limit(cells) <= num_blanks;
    if (cells[src_xnum - 1].next_char_was_wrapped) return true;
    index_type x = 0;
    while (x < src_xnum && cells[x].ch_and_idx == BLANK_CHAR) x++;
    return x < src_xnum;
}

static bool
init_src_line(Rewrap *r) {
    bool newline_needed = !r->prev_src_line_ended_with_wrap;
    init_src_line_basic(r, r->src.y, &r->src.line, true);
    r->src_x_limit = src_xnum;
    r->prev_src_line_ended_with_wrap = r->src.line.cpu_cells[src_xnum - 1].next_char_was_wrapped;
    r->src.line.cpu_cells[src_xnum - 1].next_char_was_wrapped = false;
    // Trim trailing blanks
    while (r->src_x_limit && r->src.line.cpu_cells[r->src_x_limit - 1].ch_and_idx == BLANK_CHAR) r->src_x_limit--;
    r->src.x = 0;
    r->current_src_line_has_multline_cells = false;
    for (index_type i = 0; i < r->src_x_limit; i++)
        if (r->src.line.cpu_cells[i].is_multicell && r->src.line.cpu_cells[i].scale > 1) {
            r->current_src_line_has_multline_cells = true;
            break;
        }
    if (r->src_x_limit < src_xnum && r->prev_src_line_ended_with_wrap && trailing_blanks_are_padding(r, src_xnum - r->src_x_limit)) r->src_x_limit = src_xnum;
    return newline_needed;
}

#define set_dest_line_attrs(dest_y)                     \
    r->dest.lb->line_attrs[dest_y] = r->src.line.attrs; \
    r->src.line.attrs.prompt_kind = UNKNOWN_PROMPT_KIND;

static LineAttrs *
dest_row_attrs(Rewrap *r) {
    return r->dest_line_from_linebuf ? r->dest.lb->line_attrs + r->dest.y : historybuf_attrs(r->dest.hb, 0);
}

// A row joined from several lines may reorder or have placeholders if any of them may
static inline void
carry_row_flags(LineAttrs *dest, LineAttrs src) {
    if (src.bidi_may_reorder) dest->bidi_may_reorder = true;
    if (src.has_image_placeholders) dest->has_image_placeholders = true;
}

static void
first_dest_line(Rewrap *r) {
    r->dest_row++;
    if (r->src.hb_count) {
        historybuf_next_dest_line(r->dest.hb, r->as_ansi_buf, &r->src.line, 0, &r->dest.line, false);
        r->src.line.attrs.prompt_kind = UNKNOWN_PROMPT_KIND;
    } else {
        r->dest_line_from_linebuf = true;
        linebuf_init_line_at(r->dest.lb, 0, &r->dest.line);
        set_dest_line_attrs(0);
    }
}

static void
move_placed_cursors_up(Rewrap *r) {
    // the rows written so far moved up by one, the cursors placed on them must follow
    for (TrackCursor *t = r->cursors; !t->is_sentinel; t++) {
        if (!t->placed) continue;
        if (t->dest_y) t->dest_y--;
        else t->scrolled_off++;
    }
}

static index_type
linebuf_next_dest_line(Rewrap *r, bool continued) {
#define dest_y r->dest.y
    LineBuf *dest = r->dest.lb;
    linebuf_set_last_char_as_continuation(dest, dest_y, continued);
    if (dest_y >= dest->ynum - 1) {
        linebuf_index(dest, 0, dest->ynum - 1);
        if (r->dest.hb != NULL) {
            linebuf_init_line(dest, dest->ynum - 1);
            dest->line->attrs.has_dirty_text = true;
            historybuf_add_line(r->dest.hb, dest->line, r->as_ansi_buf);
            historybuf_note_bidi(r->dest.hb, dest->line->attrs);
        }
        linebuf_clear_line(dest, dest->ynum - 1, true);
        move_placed_cursors_up(r);
    } else dest_y++;
    linebuf_init_line_at(dest, dest_y, &r->dest.line);
    set_dest_line_attrs(dest_y);
    return dest_y;
#undef dest_y
}


static void
next_dest_line(Rewrap *r, bool continued) {
    r->dest_row++;
    r->dest.x = 0;
    // the new row has the attrs of the src line
    r->join_bidi_record = false;
    r->current_dest_line_has_multiline_cells = false;
    if (r->dest_line_from_linebuf) {
        r->dest.y = linebuf_next_dest_line(r, continued);
    } else if (r->src_is_in_linebuf) {
        r->dest_line_from_linebuf = true;
        r->dest.y = 0;
        linebuf_init_line_at(r->dest.lb, 0, &r->dest.line);
        set_dest_line_attrs(0);
        if (continued && r->dest.hb && r->dest.hb->count) {
            historybuf_init_line(r->dest.hb, 0, r->dest.hb->line);
            r->dest.hb->line->cpu_cells[dest_xnum - 1].next_char_was_wrapped = true;
        }
    } else {
        r->dest.y = historybuf_next_dest_line(r->dest.hb, r->as_ansi_buf, &r->src.line, r->dest.y, &r->dest.line, continued);
        r->src.line.attrs.prompt_kind = UNKNOWN_PROMPT_KIND;
    }
    if (r->sb->line_attrs[0].has_dirty_text) {
        CPUCell *cpu_cells;
        linebuf_init_cells(r->sb, 0, &cpu_cells, NULL);
        memcpy(r->dest.line.cpu_cells, cpu_cells, dest_xnum * sizeof(cpu_cells[0]));
        carry_row_flags(dest_row_attrs(r), r->sb->line_attrs[0]);
        r->current_dest_line_has_multiline_cells = true;
    }
    linebuf_index(r->sb, 0, r->sb->ynum - 1);
    if (r->sb->line_attrs[r->sb->ynum - 1].has_dirty_text) { linebuf_clear_line(r->sb, r->sb->ynum - 1, true); }
}

static void
update_tracked_cursors(Rewrap *r, index_type num_cells, index_type src_y, index_type dest_y, index_type x_limit) {
    if (!r->src_is_in_linebuf) return;
    src_y -= r->src.hb_count;
    for (TrackCursor *t = r->cursors; !t->is_sentinel; t++) {
        if (t->y == src_y && r->src.x <= t->x && (t->x < r->src.x + num_cells || t->x >= x_limit)) {
            t->dest_y = dest_y;
            t->dest_x = r->dest.x + (t->x - r->src.x);
            t->pending_wrap = t->dest_x == dest_xnum;
            if (t->dest_x > dest_xnum) t->dest_x = dest_xnum;
            t->placed = true;
        }
    }
}

static bool
find_space_in_dest_line(Rewrap *r, index_type num_cells) {
    while (r->dest.x + num_cells <= dest_xnum) {
        index_type before = r->dest.x;
        for (index_type x = r->dest.x; x < r->dest.x + num_cells; x++) {
            if (r->dest.line.cpu_cells[x].is_multicell) {
                // past the cells of the char, which can be partial
                r->dest.x = multicell_char_columns(r->dest.line.cpu_cells, dest_xnum, x).limit;
                break;
            }
        }
        if (before == r->dest.x) return true;
    }
    return false;
}

static void
keep_padding_before_wide_char(Rewrap *r) {
    // The next char is wrapped to the next row and can leave blanks after the
    // last cell copied to this row. If that cell is blank as well, make it a
    // space, so that the next rewrap can tell them apart.
    if (!r->dest.x) return;
    CPUCell *c = r->dest.line.cpu_cells + r->dest.x - 1;
    if (c->ch_and_idx == BLANK_CHAR && !c->is_multicell) cell_set_char(c, ' ');
}

static void
find_space_in_dest(Rewrap *r, index_type num_cells) {
    while (!find_space_in_dest_line(r, num_cells)) {
        if (num_cells > 1) keep_padding_before_wide_char(r);
        next_dest_line(r, true);
    }
}

static void
copy_range(Line *src, index_type src_at, Line *dest, index_type dest_at, index_type num) {
    // render data is not copied as all rewrapped lines are marked dirty
    memcpy(dest->cpu_cells + dest_at, src->cpu_cells + src_at, num * sizeof(CPUCell));
}

// A continuation joined onto a destination row without a bidi record brings its own
static void
join_bidi_record(Rewrap *r) {
    r->join_bidi_record = false;
    LineAttrs *a = dest_row_attrs(r);
    if (a->bidi_stamp != BIDI_STAMP_NONE) return;
    line_attrs_set_bidi(a, r->src.line.attrs);
    if (!r->dest_line_from_linebuf) r->dest.hb->bidi_stamped = true;
}

// A placeholder without a row or column has those that follow from the cell to
// the left of it, so when it is no longer next to the same cell, they are added.
// Must be called just after it is copied.
static void
make_placeholder_explicit(Rewrap *r) {
    if (r->placeholder.y != r->src.y || r->placeholder.x > r->src.x) {
        zero_at_ptr(&r->placeholder);
        r->placeholder.y = r->src.y;
    }
    RAII_ListOfChars(lc);
    while (r->placeholder.x <= r->src.x) next_image_placeholder(r->src.line.cpu_cells + r->placeholder.x++, r->src.line.text_cache, &lc, &r->placeholder.p);
    const ImagePlaceholder *p = &r->placeholder.p;
    if (!p->present) return;
    const char_type row = num_to_diacritic(p->row), col = num_to_diacritic(p->col), id = num_to_diacritic(p->image_id_higher8);
    if (!row || !col || !id) return; // cannot be expressed
    lc.count = 4;
    lc.chars[0] = IMAGE_PLACEHOLDER_CHAR;
    lc.chars[1] = row;
    lc.chars[2] = col;
    lc.chars[3] = id;
    cell_set_chars(r->dest.line.cpu_cells + r->dest.x, r->src.line.text_cache, &lc);
}

static inline void
cells_copied(Rewrap *r, index_type num) {
    // Must be called after num cells are copied from (src.x, src.y) to (dest.x, dest.y)
    const LineAttrs a = r->src.line.attrs;
    if (UNLIKELY(a.bidi_may_reorder || a.has_image_placeholders)) {
        carry_row_flags(dest_row_attrs(r), a);
        if (a.has_image_placeholders) {
            // The cell to the left can change in the middle of a row as well, when skipping over multiline chars
            const bool same_left_cell =
                r->src.x ? (r->copied.src_x == r->src.x && r->copied.src_y == r->src.y && r->copied.dest_x == r->dest.x && r->copied.dest_row == r->dest_row)
                         : !r->dest.x;
            if (!same_left_cell) make_placeholder_explicit(r);
            r->copied.src_x = r->src.x + num;
            r->copied.src_y = r->src.y;
            r->copied.dest_x = r->dest.x + num;
            r->copied.dest_row = r->dest_row;
        }
    }
}

// Place the positions in the cells of the current src row before x_limit, when
// the cell at src.x is moved to dest.x in the current dest row
static inline void
place_positions(Rewrap *r, int64_t x_limit) {
    for (; r->positions.next < r->positions.limit && r->positions.items[r->positions.next].column < x_limit; r->positions.next++) {
        TrackedPosition *p = r->positions.items + r->positions.next;
        p->row = r->dest_row;
        p->column += (int64_t)r->dest.x - r->src.x;
    }
}

static inline void
begin_positions_in_src_row(Rewrap *r) {
    if (LIKELY(r->positions.next >= r->positions.count)) return;
    const int64_t row = (int64_t)r->src.y - r->src.hb_count;
    while (r->positions.limit < r->positions.count && r->positions.items[r->positions.limit].row == row) r->positions.limit++;
}

static void
begin_positions(Rewrap *r) {
    // The rows above those being rewrapped keep their distance from them
    for (; r->positions.next < r->positions.count && r->positions.items[r->positions.next].row < -(int64_t)r->src.hb_count; r->positions.next++)
        r->positions.items[r->positions.next].row += r->src.hb_count;
    r->positions.limit = r->positions.next;
}

static void
finish_positions(Rewrap *r) {
    if (!r->positions.count) return;
    // The rows below the content keep their distance from it
    for (; r->positions.next < r->positions.count; r->positions.next++)
        r->positions.items[r->positions.next].row += r->dest_row + 1 - (int64_t)r->num_content_lines_before;
    const int64_t top_row_of_screen = r->dest_line_from_linebuf ? r->dest_row - r->dest.y : r->dest_row + 1;
    for (size_t i = 0; i < r->positions.count; i++) r->positions.items[i].row -= top_row_of_screen;
}

static void
copy_multiline_extra_lines(Rewrap *r, index_type mc_width, index_type num_rows) {
    // Copy the rows below the first of the multicell char at the src and dest
    // positions, num_rows in all, which src_rows_continuing_char() has checked
    // are present in src. The bound is kept so that this never reads out of bounds.
    const index_type num_src_lines = r->src.hb_count + r->src.lb->ynum;
    for (index_type i = 1; i < num_rows && i <= r->sb->ynum && r->src.y + i < num_src_lines; i++) {
        init_src_line_basic(r, r->src.y + i, &r->src.scratch_line, false);
        linebuf_init_line_at(r->sb, i - 1, &r->dest.scratch_line);
        linebuf_mark_line_dirty(r->sb, i - 1);
        copy_range(&r->src.scratch_line, r->src.x, &r->dest.scratch_line, r->dest.x, mc_width);
        r->sb->line_attrs[i - 1].bidi_may_reorder |= r->src.scratch_line.attrs.bidi_may_reorder;
        update_tracked_cursors(r, mc_width, r->src.y + i, r->dest.y + i, src_xnum + 10000 /* ensure cursor is moved only if in region being copied */);
    }
}

static index_type
src_rows_continuing_char(Rewrap *r, MulticellColumns cols, int step, index_type max) {
    // The number of src rows, up to max, below the current one when step is 1
    // and above it when step is -1, that continue the multicell char whose
    // cells in the current row are in the columns cols, with the same columns.
    // Chars can be partial, with some of their rows scrolled off, torn, or
    // drawn partially, so rows are not trusted to be present.
    const CPUCell ref = r->src.line.cpu_cells[cols.start];
    const int64_t num_src_lines = r->src.hb_count + r->src.lb->ynum;
    for (index_type n = 0; n < max; n++) {
        const int dy = step * (int)(n + 1);
        const int64_t y = (int64_t)r->src.y + dy;
        if (y < 0 || y >= num_src_lines) return n;
        // The src row is got from where it is, regardless of how far the
        // copying has progressed, as the row above can be in the history
        // while the current one is in the linebuf. src is not modified while
        // copying, so the rows above are intact.
        if (y >= (int64_t)r->src.hb_count) linebuf_init_line_at(r->src.lb, (index_type)(y - r->src.hb_count), &r->src.scratch_line);
        else historybuf_init_line(r->src.hb, r->src.hb->count - (index_type)y - 1, &r->src.scratch_line);
        const CPUCell *other = r->src.scratch_line.cpu_cells;
        if (!continues_multicell_char(other + cols.start, &ref, (index_type)((int)ref.y + dy))) return n;
        const MulticellColumns ocols = multicell_char_columns(other, src_xnum, cols.start);
        if (ocols.start != cols.start || ocols.limit != cols.limit) return n;
    }
    return max;
}

static void
multiline_copy_src_to_dest(Rewrap *r) {
    CPUCell *c;
    index_type mc_width;
    while (r->src.x < r->src_x_limit) {
        c = &r->src.line.cpu_cells[r->src.x];
        index_type num_rows = 1;
        if (c->is_multicell) {
            // The char can be partial, missing some of its columns or rows,
            // so only the cells that actually continue it are copied, as a
            // block, from the top row of the part of it present
            const MulticellColumns cols = multicell_char_columns(r->src.line.cpu_cells, src_xnum, r->src.x);
            mc_width = cols.limit - r->src.x;
            if (mc_width > dest_xnum) {
                update_tracked_cursors(r, mc_width, r->src.y, r->dest.y, r->src_x_limit);
                place_positions(r, (int64_t)r->src.x + mc_width);
                r->src.x += mc_width;
                continue;
            }
            if (c->y && src_rows_continuing_char(r, cols, -1, 1)) {
                // copied with the row above
                place_positions(r, (int64_t)r->src.x + mc_width);
                r->src.x += mc_width;
                continue;
            }
            if (c->scale > c->y + 1u) num_rows += src_rows_continuing_char(r, cols, 1, c->scale - c->y - 1u);
        } else mc_width = 1;
        find_space_in_dest(r, mc_width);
        copy_range(&r->src.line, r->src.x, &r->dest.line, r->dest.x, mc_width);
        if (UNLIKELY(r->join_bidi_record)) join_bidi_record(r);
        cells_copied(r, mc_width);
        update_tracked_cursors(r, mc_width, r->src.y, r->dest.y, r->src_x_limit);
        place_positions(r, (int64_t)r->src.x + mc_width);
        if (num_rows > 1) copy_multiline_extra_lines(r, mc_width, num_rows);
        r->src.x += mc_width;
        r->dest.x += mc_width;
    }
}


static void
fast_copy_src_to_dest(Rewrap *r) {
    CPUCell *c;
    while (r->src.x < r->src_x_limit) {
        if (r->dest.x >= dest_xnum) {
            if (r->src.line.cpu_cells[r->src.x].is_multicell) keep_padding_before_wide_char(r);
            next_dest_line(r, true);
            if (r->current_dest_line_has_multiline_cells) {
                multiline_copy_src_to_dest(r);
                return;
            }
        }
        index_type num = MIN(r->src_x_limit - r->src.x, dest_xnum - r->dest.x);
        if (num && (c = &r->src.line.cpu_cells[r->src.x + num - 1])->is_multicell && c->x != mcd_x_limit(c) - 1) {
            // we have a split multicell at the right edge of the copy region
            multiline_copy_src_to_dest(r);
            return;
        }
        copy_range(&r->src.line, r->src.x, &r->dest.line, r->dest.x, num);
        if (UNLIKELY(r->join_bidi_record)) join_bidi_record(r);
        cells_copied(r, num);
        update_tracked_cursors(r, num, r->src.y, r->dest.y, r->src_x_limit);
        place_positions(r, (int64_t)r->src.x + num);
        r->src.x += num;
        r->dest.x += num;
    }
}


static void
rewrap(Rewrap *r) {
    r->src.hb_count = r->src.hb ? r->src.hb->count : 0;
    // Fast path
    if (r->dest.lb->xnum == r->src.lb->xnum && r->dest.lb->ynum == r->src.lb->ynum) {
        memcpy(r->dest.lb->line_map, r->src.lb->line_map, sizeof(index_type) * r->src.lb->ynum);
        memcpy(r->dest.lb->line_attrs, r->src.lb->line_attrs, sizeof(LineAttrs) * r->src.lb->ynum);
        memcpy(r->dest.lb->cpu_cell_buf, r->src.lb->cpu_cell_buf, (size_t)r->src.lb->xnum * r->src.lb->ynum * sizeof(CPUCell));
        memcpy(r->dest.lb->render_cell_buf, r->src.lb->render_cell_buf, (size_t)r->src.lb->xnum * r->src.lb->ynum * sizeof(RenderCell));
        r->num_content_lines_before = r->src.lb->ynum;
        if (r->dest.hb && r->src.hb) historybuf_fast_rewrap(r->dest.hb, r->src.hb, r->src.hb->count, r->consume_src_hb);
        if (r->dest.hb) r->dest_hb_num_pushed_from_history = r->dest.hb->num_pushed;
        r->dest_hb_boundary_known = true;
        r->dest.y = r->src.lb->ynum - 1;
        return;
    }

    setup_line(r->src.lb->text_cache, src_xnum, &r->src.line);
    setup_line(r->src.lb->text_cache, dest_xnum, &r->dest.line);
    setup_line(r->src.lb->text_cache, src_xnum, &r->src.scratch_line);
    setup_line(r->src.lb->text_cache, dest_xnum, &r->dest.scratch_line);

    exclude_empty_lines_at_bottom(r);
    begin_positions(r);

    for (; r->src.y < r->num_content_lines_before + r->src.hb_count; r->src.y++) {
        if (init_src_line(r)) {
            if (r->src.y) next_dest_line(r, false);
            else first_dest_line(r);
        } else r->join_bidi_record = line_has_bidi_record(&r->src.line.attrs, &r->src.line);
        begin_positions_in_src_row(r);
        if (r->current_src_line_has_multline_cells || r->current_dest_line_has_multiline_cells) multiline_copy_src_to_dest(r);
        else fast_copy_src_to_dest(r);
        // those after the text of the line stay at the same distance from its end
        place_positions(r, INT64_MAX);
    }
    // The lower rows of multiline chars are written to dest from sb when moving to
    // the next dest line. If the src ended without that happening, for example,
    // because the lines after a multiline char were continuations that fit on
    // its first row, write out the remaining rows.
    for (index_type i = 0; i < r->sb->ynum && r->sb->line_attrs[0].has_dirty_text; i++) next_dest_line(r, false);
    finish_positions(r);
    // the screen had no content
    if (!r->dest_hb_boundary_known && r->dest.hb) r->dest_hb_num_pushed_from_history = r->dest.hb->num_pushed;
}

static index_type
reusable_history_lines(HistoryBuf *hb) {
    // count of oldest lines that rewrap to themselves at the same width
    index_type xnum = hb->xnum, ans = 0;
    bool prev_wrapped = false, prev_full = false;
    Line l = {.xnum = xnum, .text_cache = hb->text_cache};
    for (index_type y = 0; y + 1 < hb->count; y++) {
        historybuf_init_line(hb, hb->count - y - 1, &l);
        CPUCell *c = l.cpu_cells;
        index_type limit = xnum;
        while (limit && c[limit - 1].ch_and_idx == BLANK_CHAR) limit--;
        if (prev_wrapped && (!prev_full || !limit)) return ans;
        if (limit && c[limit - 1].is_multicell && c[limit - 1].x != mcd_x_limit(c + limit - 1) - 1) return ans;
        for (index_type x = 0; x < limit; x++)
            if (c[x].is_multicell && c[x].scale > 1) return ans;
        prev_wrapped = c[xnum - 1].next_char_was_wrapped;
        prev_full = limit == xnum;
        if (!prev_wrapped) ans = y + 1;
    }
    return ans;
}

static void
clear_trailing_blanks(HistoryBuf *hb, index_type count) {
    Line l = {.xnum = hb->xnum, .text_cache = hb->text_cache};
    for (index_type y = 0; y < count; y++) {
        historybuf_init_line(hb, hb->count - y - 1, &l);
        index_type limit = l.xnum;
        while (limit && l.cpu_cells[limit - 1].ch_and_idx == BLANK_CHAR) limit--;
        zero_at_ptr_count(l.cpu_cells + limit, l.xnum - limit);
    }
}

ResizeResult
resize_screen_buffers(
    LineBuf *lb,
    HistoryBuf *hb,
    HistoryResizeMode hb_mode,
    index_type lines,
    index_type columns,
    ANSIBuf *as_ansi_buf,
    TrackCursor *cursors,
    const TrackedPositions *positions) {
    ResizeResult ans = {0};
    ans.lb = alloc_linebuf(lines, columns, lb->text_cache);
    if (!ans.lb) return ans;
    ans.lb->bidi_stamped = lb->bidi_stamped;
    RAII_PyObject(raii_nlb, (PyObject *)ans.lb);
    (void)raii_nlb;
    // sb holds the rows below the first row of multiline chars
    static_assert((SCALE_BITS << 1) >= (1u << SCALE_BITS) - 2u, "sb is too small for the tallest multiline char");
    LineBuf *sb = alloc_linebuf(SCALE_BITS << 1, columns, lb->text_cache);
    if (!sb) return ans;
    RAII_PyObject(scratch, (PyObject *)sb);
    (void)scratch;
    HistoryBuf *src_hb = hb;
    index_type reused = 0;
    RAII_PyObject(raii_tail, NULL);
    if (hb) {
        if (hb_mode == HISTORY_CONSUME && columns == lb->xnum && lines != lb->ynum) reused = reusable_history_lines(hb);
        // copying a long tail would cost more than a plain rewrap
        if (reused < hb->count - reused) reused = 0;
        if (reused) {
            src_hb = alloc_historybuf(hb->count - reused, columns, 0, hb->text_cache);
            if (!src_hb) return ans;
            raii_tail = (PyObject *)src_hb;
            Line l = {.xnum = columns, .text_cache = hb->text_cache};
            for (index_type y = reused; y < hb->count; y++) {
                historybuf_init_line(hb, hb->count - y - 1, &l);
                historybuf_add_line(src_hb, &l, as_ansi_buf);
                historybuf_note_bidi(src_hb, l.attrs);
            }
        }
        ans.hb = historybuf_alloc_for_rewrap(columns, hb);
        if (!ans.hb) return ans;
    }
    // Nothing below this point may fail, as hb is modified and, with
    // HISTORY_CONSUME, its storage is moved into ans.hb, both here and in the
    // fast path of rewrap(). All allocations must be done above.
    if (reused) {
        clear_trailing_blanks(hb, reused);
        historybuf_fast_rewrap(ans.hb, hb, reused, true);
    }
    RAII_PyObject(raii_nhb, (PyObject *)ans.hb);
    (void)raii_nhb;
    Rewrap r = {
        .src = {.lb = lb, .hb = src_hb},
        .dest = {.lb = ans.lb, .hb = ans.hb, .y = reused},
        .as_ansi_buf = as_ansi_buf,
        .cursors = cursors,
        .sb = sb,
        .dest_row = -1,
        .consume_src_hb = hb_mode != HISTORY_PRESERVE,
    };
    if (positions) {
        r.positions.items = positions->items;
        r.positions.count = positions->count;
    }
    for (TrackCursor *t = cursors; !t->is_sentinel; t++) {
        t->dest_x = t->x;
        t->dest_y = t->y;
        t->placed = false;
        t->scrolled_off = 0;
        t->pending_wrap = t->x >= lb->xnum;
    }
    rewrap(&r);
    ans.num_content_lines_before = r.num_content_lines_before;
    ans.num_content_lines_after = MIN(r.dest.y + 1, ans.lb->ynum);
    ans.hb_num_pushed_from_history = r.dest_hb_num_pushed_from_history;
    ans.hb_history_x = r.dest_hb_history_x;
    if (hb) historybuf_finish_rewrap(ans.hb, hb);
    for (unsigned i = 0; i < ans.num_content_lines_after; i++) linebuf_mark_line_dirty(ans.lb, i);
    for (TrackCursor *t = cursors; !t->is_sentinel; t++) {
        t->dest_x = MIN(t->dest_x, columns);
        t->dest_y = MIN(t->dest_y, lines);
    }
    Py_INCREF(raii_nlb);
    Py_XINCREF(raii_nhb);
    ans.ok = true;
    return ans;
}

static void
nuke_in_line(CPUCell *cp, index_type start, index_type x_limit) {
    for (index_type x = start; x < x_limit; x++) {
        cell_set_char(cp + x, 0);
        cell_clear_multicell(cp + x);
    }
}

static void
nuke_multicell_char_at(LineBuf *lb, index_type x_, index_type y_) {
    CPUCell *cp;
    linebuf_init_cells(lb, y_, &cp, NULL);
    const CPUCell ref = cp[x_];
    // only the adjacent rows that continue the char, as it may be partial or torn
    index_type y_start = y_, y_limit = y_ + 1;
    while (y_start > 0 && y_ - y_start < ref.y && continues_multicell_char(linebuf_cpu_cells_for_line(lb, y_start - 1) + x_, &ref, ref.y - (y_ - y_start) - 1))
        y_start--;
    while (y_limit < lb->ynum && y_limit - y_ + ref.y < ref.scale &&
           continues_multicell_char(linebuf_cpu_cells_for_line(lb, y_limit) + x_, &ref, ref.y + (y_limit - y_)))
        y_limit++;
    while (cp[x_].x && x_ > 0) x_--;
    index_type x_limit = MIN(lb->xnum, x_ + mcd_x_limit(&cp[x_]));
    for (index_type y = y_start; y < y_limit; y++) {
        linebuf_init_cells(lb, y, &cp, NULL);
        nuke_in_line(cp, x_, x_limit);
        linebuf_mark_line_dirty(lb, y);
    }
}


ResizeResult
resize_screen_buffer_without_rewrap(LineBuf *lb, index_type lines, index_type columns, TrackCursor *cursors) {
    ResizeResult ans = {0};
    ans.lb = alloc_linebuf(lines, columns, lb->text_cache);
    if (!ans.lb) return ans;
    ans.lb->bidi_stamped = lb->bidi_stamped;
    Rewrap r = {
        .src = {.lb = lb},
    };
    exclude_empty_lines_at_bottom(&r);
    ans.num_content_lines_before = r.num_content_lines_before;
    ans.num_content_lines_after = MIN(lines, r.num_content_lines_before);

    index_type xcommon = MIN(lb->xnum, ans.lb->xnum);
    for (index_type y = 0; y < ans.num_content_lines_after; y++) {
        linebuf_init_line(lb, y);
        linebuf_init_line(ans.lb, y);
        ans.lb->line_attrs[y] = lb->line_attrs[y];
        ans.lb->line_attrs[y].has_dirty_text = true;
        memcpy(ans.lb->line->cpu_cells, lb->line->cpu_cells, xcommon * sizeof(lb->line->cpu_cells[0]));
        memcpy(ans.lb->line->render_cells, lb->line->render_cells, xcommon * sizeof(lb->line->render_cells[0]));
        if (xcommon > lb->line->xnum) {
            // extend the colors/styles of the last cell to edge
            const uint32_t style_idx = lb->line->cpu_cells[xcommon - 1].style_idx;
            for (index_type x = xcommon; x < ans.lb->line->xnum; x++) ans.lb->line->cpu_cells[x].style_idx = style_idx;
        } else if (xcommon < lb->line->xnum) {
            // remove multicell chars that were split at the right edge
            index_type last_x = xcommon - 1;
            CPUCell *c = ans.lb->line->cpu_cells + last_x;
            if (c->is_multicell && c->x + 1u < mcd_x_limit(c)) {
                while (ans.lb->line->cpu_cells[last_x].x && last_x > 0) last_x--;
                nuke_in_line(ans.lb->line->cpu_cells, last_x, ans.lb->line->xnum);
            }
        }
    }
    // Fill new empty lines at the bottom with the most common background color
    // from the existing content, so expanding the screen looks visually smooth
    // without flashing app-specific colors (e.g. a statusline at the last row).
    if (ans.num_content_lines_before < lines) {
        uint32_t fill_bg = 0;
        bg_freq_map freq;
        vt_init(&freq);
        const CellStyleTable *t = tc_style_table(lb->text_cache);
        for (index_type y = 0; y < ans.num_content_lines_after; y++) {
            CPUCell *cp;
            linebuf_init_cells(lb, y, &cp, NULL);
            for (index_type x = 0; x < lb->xnum; x++) {
                bg_freq_map_itr itr = vt_get_or_insert(&freq, style_table_get(t, cp[x].style_idx)->bg, 0);
                if (!vt_is_end(itr)) itr.data->val++;
            }
        }
        uint32_t best_count = 0;
        vt_create_for_loop(bg_freq_map_itr, itr, &freq) {
            if (itr.data->val > best_count) {
                best_count = itr.data->val;
                fill_bg = itr.data->key;
            }
        }
        vt_cleanup(&freq);
        if (fill_bg) {
            CellStyleTable *t = tc_style_table(ans.lb->text_cache);
            uint32_t style_cache = 0;
            for (index_type y = ans.num_content_lines_after; y < ans.lb->ynum; y++) {
                linebuf_init_line(ans.lb, y);
                for (index_type x = 0; x < ans.lb->xnum; x++) {
                    CellStyle st = *style_table_get(t, ans.lb->line->cpu_cells[x].style_idx);
                    st.bg = fill_bg;
                    ans.lb->line->cpu_cells[x].style_idx = style_table_intern_cached(t, &st, &style_cache);
                }
            }
        }
    }
    if (ans.num_content_lines_after && (ans.num_content_lines_after < ans.num_content_lines_before || ans.num_content_lines_after < lines)) {
        // delete multicell chars split at the bottom, and chars that were cut
        // off at the bottom of the screen but no longer are, as there are now
        // lines below them
        linebuf_init_line(ans.lb, ans.num_content_lines_after - 1);
        for (index_type x = 0; x < ans.lb->xnum; x++) {
            CPUCell *c = ans.lb->line->cpu_cells + x;
            if (c->is_multicell && c->y < c->scale - 1) nuke_multicell_char_at(ans.lb, x, ans.num_content_lines_after - 1);
        }
    }
    for (TrackCursor *tc = cursors; !tc->is_sentinel; tc++) {
        // waiting to wrap before, or just past the last cell after the resize
        tc->pending_wrap = tc->x >= lb->xnum || tc->x == ans.lb->xnum;
        tc->dest_x = MIN(tc->x, ans.lb->xnum - 1);
        tc->dest_y = MIN(tc->y, ans.lb->ynum - 1);
    }
    ans.ok = true;
    return ans;
}
