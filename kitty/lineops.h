/*
 * Copyright (C) 2017 Kovid Goyal <kovid at kovidgoyal.net>
 *
 * Distributed under terms of the GPL3 license.
 */

#pragma once

#include "history.h"
#include "line-buf.h"
#include "unicode-data.h"

static inline bool
set_named_attribute_on_line(CellStyleTable *t, CPUCell *cells, RenderCell *render_cells, const char *which, uint16_t val, index_type xnum) {
    // Set a single attribute on all cells in the line
    if (strcmp("mark", which) == 0) {
        if (render_cells)
            for (index_type i = 0; i < xnum; i++) render_cells[i].mark = val;
        return true;
    }
    uint32_t cache = 0;
#define s(q)                                                                \
    if (strcmp(#q, which) == 0) {                                           \
        for (index_type i = 0; i < xnum; i++) {                             \
            CellStyle st = *style_table_get(t, cells[i].style_idx);         \
            st.attrs.q = val;                                               \
            cells[i].style_idx = style_table_intern_cached(t, &st, &cache); \
        }                                                                   \
        return true;                                                        \
    }
    s(reverse);
    s(strike);
    s(dim);
    s(bold);
    s(italic);
    s(decoration);
    return false;
#undef s
}


static inline void
copy_line(const Line *src, Line *dest) {
    // Copies the render data only if both lines have it, otherwise the render
    // data of dest is stale and dest must be marked dirty.
    const index_type n = MIN(src->xnum, dest->xnum);
    memcpy(dest->cpu_cells, src->cpu_cells, sizeof(CPUCell) * n);
    if (dest->render_cells) {
        if (src->render_cells) memcpy(dest->render_cells, src->render_cells, sizeof(RenderCell) * n);
        else memset(dest->render_cells, 0, sizeof(RenderCell) * n);
    }
}

static inline void
clear_chars_in_line(CPUCell *cpu_cells, index_type xnum, char_type ch) {
    // Clear only the char part of each cell, the rest must have been cleared by a memset or similar
    if (ch) {
        const CPUCell c = {.ch_or_idx = ch};
        for (index_type i = 0; i < xnum; i++) cpu_cells[i] = c;
    }
}

static inline index_type
xlimit_for_line(const Line *line) {
    index_type xlimit = line->xnum;
    while (xlimit > 0 && !line->cpu_cells[xlimit - 1].ch_and_idx) xlimit--;
    return xlimit;
}

static inline bool
cell_is_tab_filler(const CPUCell *c) {
    // Whether c is a space written by a tab, rather than one that is part of the
    // text. They are marked with natural_width, which only multicell chars use.
    return !c->is_multicell && c->natural_width && cell_is_char(c, ' ');
}

static inline bool
blanks_are_text(index_type num_blanks, const CPUCell *next_line, index_type xnum) {
    // Whether the blanks at the end of a line that continues on next_line are part of
    // the text, for example, the cursor was moved over them to indent the text after
    // them. Otherwise, they are there only because the next char was too wide to fit
    // in them, see keep_padding_before_wide_char() in resize.c.
    if (next_line[0].is_multicell) return !next_line[0].y && mcd_x_limit(next_line) <= num_blanks;
    if (next_line[xnum - 1].next_char_was_wrapped) return true;
    index_type x = 0;
    while (x < xnum && !next_line[x].ch_and_idx) x++;
    return x < xnum;
}

static inline index_type
limit_of_wrapped_line(const Line *line, index_type limit, const CPUCell *next_line) {
    // The limit from xlimit_for_line() with the blanks at the end of the line that are text. next_line can be NULL.
    if (limit >= line->xnum || !line->cpu_cells[line->xnum - 1].next_char_was_wrapped || !next_line) return limit;
    // the space next to multiline chars is always treated as left by them
    if (limit && line->cpu_cells[limit - 1].is_multicell && line->cpu_cells[limit - 1].scale > 1) return limit;
    return blanks_are_text(line->xnum - limit, next_line, line->xnum) ? line->xnum : limit;
}

// The part of an image a cell with a Unicode placeholder shows. The row, column
// and most significant byte of the image id start from one, zero is unknown.
typedef struct ImagePlaceholder {
    uint32_t image_id_lower24, image_id_higher8, placement_id, row, col;
    bool present;
} ImagePlaceholder;

// Reads the placeholder in a cell, p must be that of the cell to the left of it
// and is replaced. Returns whether it continues the one to the left, whose values
// are used for those that it does not have.
static inline bool
next_image_placeholder(const CPUCell *c, const TextCache *tc, ListOfChars *lc, ImagePlaceholder *p) {
    if (cell_first_char(c, tc) != IMAGE_PLACEHOLDER_CHAR) {
        *p = (ImagePlaceholder){0};
        return false;
    }
    // The lower 24 bits of the image id are encoded in the foreground color,
    // and the placement id is (optionally) in the underline color. Just take the
    // 24 most significant bits of the color. This works both for 24-bit and 8-bit colors.
    const CellStyle *st = style_table_get(tc_style_table(tc), c->style_idx);
    ImagePlaceholder cur = {.image_id_lower24 = (st->fg >> 8) & 0xffffff, .placement_id = (st->decoration_fg >> 8) & 0xffffff, .present = true};
    text_in_cell(c, tc, lc);
    // If the char has diacritics, use them as row and column indices.
    if (lc->count > 1 && lc->chars[1]) cur.row = diacritic_to_num(lc->chars[1]);
    if (lc->count > 2 && lc->chars[2]) cur.col = diacritic_to_num(lc->chars[2]);
    // The third diacritic is used to encode the higher 8 bits of the image id (optional).
    if (lc->count > 3 && lc->chars[3]) cur.image_id_higher8 = diacritic_to_num(lc->chars[3]);
    // The placeholder to the left is continued if the lower 24 bits of the image id and
    // the placement id are the same as in it and everything else is unknown or compatible with it.
    const bool continues = p->present && cur.image_id_lower24 == p->image_id_lower24 && cur.placement_id == p->placement_id &&
                           (!cur.row || cur.row == p->row) && (!cur.col || cur.col == p->col + 1) &&
                           (!cur.image_id_higher8 || cur.image_id_higher8 == p->image_id_higher8);
    if (continues) {
        cur.row = p->row;
        cur.col = p->col + 1;
        cur.image_id_higher8 = p->image_id_higher8;
    } else {
        cur.row = MAX(cur.row, 1u);
        cur.col = MAX(cur.col, 1u);
        cur.image_id_higher8 = MAX(cur.image_id_higher8, 1u);
    }
    *p = cur;
    return continues;
}

static inline void
line_save_cells(Line *line, index_type start, index_type num, RenderCell *render_cells, CPUCell *cpu_cells) {
    if (line->render_cells) memcpy(render_cells + start, line->render_cells + start, sizeof(RenderCell) * num);
    else memset(render_cells + start, 0, sizeof(RenderCell) * num);
    memcpy(cpu_cells + start, line->cpu_cells + start, sizeof(CPUCell) * num);
}

static inline void
line_reset_cells(Line *line, index_type start, index_type num, RenderCell *render_cells, CPUCell *cpu_cells) {
    if (line->render_cells) memcpy(line->render_cells + start, render_cells + start, sizeof(RenderCell) * num);
    memcpy(line->cpu_cells + start, cpu_cells + start, sizeof(CPUCell) * num);
}

static inline bool
line_is_empty(const Line *line) {
#if BLANK_CHAR != 0
#error This implementation is incorrect for BLANK_CHAR != 0
#endif
    for (index_type i = 0; i < line->xnum; i++)
        if (line->cpu_cells[i].ch_and_idx) return false;
    return true;
}

// Whether the line has a bidi record. A line holding no text has none: a record it kept is dropped, so that the next text written
// to it records the controls current then. The direction a leading mark set for the line's first text is not a record.
static inline bool
line_has_bidi_record(LineAttrs *a, const Line *line) {
    if (a->bidi_stamp == BIDI_STAMP_NONE) return false;
    if (!line_is_empty(line)) return true;
    line_attrs_set_bidi(a, (LineAttrs){0});
    a->bidi_may_reorder = false;
    return false;
}

// The bidi record a line's text is serialized with, see line_has_bidi_record(), 0 for none. Unlike that function it leaves a
// record kept by a line without text where it is, as serializing does not write to the line.
static inline uint8_t
line_bidi_record_for_ansi(const Line *line) {
    if (line->attrs.bidi_stamp == BIDI_STAMP_NONE || line_is_empty(line)) return 0;
    LineAttrs a = {0};
    line_attrs_set_bidi(&a, line->attrs);
    return a.val;
}

// Serializing bidi text as ANSI: the controls a paragraph was written under are set where the text of its first line holding
// a record starts and reset to their defaults where the paragraph ends, so that the state is the default at every hard line
// break and a paragraph written back is laid out as it was. Call ansi_bidi_row_start() before line_as_ansi() writes a line,
// which writes the controls opened, and ansi_bidi_row_end() after it.
static inline void
ansi_bidi_row_start(ANSILineState *s, const Line *line) {
    if (LIKELY(s->bidi_open || line->attrs.bidi_stamp == BIDI_STAMP_NONE)) return;
    s->bidi_open = s->bidi_prefix = line_bidi_record_for_ansi(line);
}
// Writes the controls opened by ansi_bidi_row_start() that line_as_ansi() did not write
void ansi_bidi_write_prefix(ANSILineState *s);
// Resets the controls of the open paragraph to their defaults
void ansi_bidi_close(ANSILineState *s);
// After a line was written, continued when the next line continues its paragraph
static inline void
ansi_bidi_row_end(ANSILineState *s, bool continued) {
    if (UNLIKELY(s->bidi_open) && !continued) ansi_bidi_close(s);
}
// Starts writing lines whose paragraph holds the record above in the lines before them, see screen_bidi_record_above(). Unless
// written is set, the output before them did not open it, so its controls are written before the first line.
static inline void
ansi_bidi_continue(ANSILineState *s, uint8_t above, bool written) {
    s->bidi_open = above;
    s->bidi_prefix = written ? 0 : above;
}

typedef Line *(get_line_func)(void *, int);
// The cells of the row y of a container, in the coordinates of its get_line_func, used by as_text_generic() to write multiline
// chars of which only some rows are present, see ANSILineState. Sets *cells to NULL when there is no such row and returns false
// when the row is not known. The cells must stay valid while the container is not modified.
typedef bool(container_row_func)(void *container, int y, const CPUCell **cells);
// The record of the lines above the first one as_text_generic() writes, see ansi_bidi_continue()
typedef uint8_t(ansi_bidi_above_func)(void *);
typedef hyperlink_id_type(ansi_hyperlink_above_func)(void *);
// The placements of images in the lines of a container that as_text_generic() writes, for the scrollback pager, see
// grman_pager_placements(). Sets *ans, which the caller frees, to those in its lines [0, lines), sorted by row and
// column, and *first_row to the row of the placements that line 0 is in. Returns their number.
typedef size_t(ansi_placements_func)(void *container, index_type lines, PagerPlacement **ans, int32_t *first_row);
void line_clear_text(Line *self, unsigned int at, unsigned int num, char_type ch);
void line_apply_cursor(Line *self, const Cursor *cursor, unsigned int at, unsigned int num, bool clear_char);
char_type line_get_char(Line *self, index_type at);
index_type line_url_start_at(Line *self, index_type x, ListOfChars *lc);
index_type line_url_end_at(Line *self, index_type x, bool, char_type, unsigned *, bool, bool, index_type, ListOfChars *);
bool url_bracket_depth(Line *self, index_type start, index_type end, char_type sentinel, unsigned *bracket_depth);
bool line_startswith_url_chars(Line *, bool, ListOfChars *);
char_type get_url_sentinel(Line *line, index_type url_start);
index_type find_char(Line *self, index_type start, char_type ch);
index_type next_char_pos(const Line *self, index_type x, index_type num);
index_type prev_char_pos(const Line *self, index_type x, index_type num);
bool line_as_ansi(Line *self, ANSILineState *s, index_type start_at, index_type stop_before, char_type prefix_char, bool skip_multiline_non_zero_lines)
    __attribute__((nonnull));
unsigned int line_length(Line *self);
size_t cell_as_unicode_for_fallback(const ListOfChars *lc, Py_UCS4 *buf, size_t sz);
size_t cell_as_utf8_for_fallback(const ListOfChars *lc, char *buf, size_t sz);
typedef bool(neighbour_row_func)(void *ctx, int dy, const CPUCell **cells);
index_type cells_of_tab_from_lines_above(const Line *self, neighbour_row_func *neighbour_row, void *neighbour_row_ctx, int *dy, index_type *tab_x);
bool unicode_in_range(
    const Line *self,
    const index_type start,
    const index_type limit,
    const bool include_cc,
    const bool add_trailing_newline,
    const bool skip_zero_cells,
    bool skip_multiline_non_zero_lines,
    // the rows around the line, as for ANSILineState, can be NULL
    bool (*neighbour_row)(void *ctx, int dy, const CPUCell **cells),
    void *neighbour_row_ctx,
    ANSIBuf *);
PyObject *line_as_unicode(Line *, bool, ANSIBuf *);

void linebuf_init_line(LineBuf *, index_type);
void linebuf_init_line_at(LineBuf *, index_type, Line *);
void linebuf_init_cells(LineBuf *lb, index_type ynum, CPUCell **c, RenderCell **r);
CPUCell *linebuf_cpu_cells_for_line(LineBuf *lb, index_type idx);
void linebuf_clear(LineBuf *, char_type ch);
void linebuf_clear_lines(LineBuf *self, const Cursor *cursor, index_type start, index_type end);
void linebuf_index(LineBuf *self, index_type top, index_type bottom);
void linebuf_reverse_index(LineBuf *self, index_type top, index_type bottom);
void linebuf_clear_line(LineBuf *self, index_type y, bool clear_attrs);
void linebuf_clear_line_text(LineBuf *self, index_type y);
void linebuf_insert_lines(LineBuf *self, unsigned int num, unsigned int y, unsigned int bottom);
void linebuf_delete_lines(LineBuf *self, index_type num, index_type y, index_type bottom);
void linebuf_copy_line_to(LineBuf *, Line *, index_type);
void linebuf_mark_line_dirty(LineBuf *self, index_type y);
void linebuf_clear_attrs_and_dirty(LineBuf *self, index_type y);
void linebuf_mark_line_clean(LineBuf *self, index_type y);
void linebuf_set_line_has_image_placeholders(LineBuf *self, index_type y, bool val);
void linebuf_set_last_char_as_continuation(LineBuf *self, index_type y, bool continued);
CPUCell *linebuf_cpu_cell_at(LineBuf *self, index_type x, index_type y);
bool linebuf_line_ends_with_continuation(LineBuf *self, index_type y);
void linebuf_refresh_sprite_positions(LineBuf *self);
void historybuf_add_line(HistoryBuf *self, const Line *line, ANSIBuf *);
bool cells_have_multiline_chars(const CPUCell *cells, index_type count);
bool historybuf_pop_line(HistoryBuf *, Line *);
void historybuf_init_line(HistoryBuf *self, index_type num, Line *l);
void historybuf_clear_marks(HistoryBuf *self);
bool historybuf_init_line_for_render(HistoryBuf *self, index_type lnum, Line *l, index_type num_rows);
bool history_buf_endswith_wrap(HistoryBuf *self);
CPUCell *historybuf_cpu_cells(HistoryBuf *self, index_type num);
bool historybuf_row_cells(HistoryBuf *self, int64_t lnum, const CPUCell **cells);
LineAttrs *historybuf_attrs(HistoryBuf *self, index_type num);
void historybuf_mark_line_clean(HistoryBuf *self, index_type y);
CPUCell *historybuf_pagerhist_last_line(HistoryBuf *self, index_type *num);
void historybuf_mark_line_dirty(HistoryBuf *self, index_type y);
void historybuf_set_line_has_image_placeholders(HistoryBuf *self, index_type y, bool val);
void historybuf_refresh_sprite_positions(HistoryBuf *self);
void historybuf_clear(HistoryBuf *self);
void historybuf_invalidate_render_cache(HistoryBuf *self);
void mark_text_in_line(PyObject *marker, Line *line, ANSIBuf *buf);
bool line_has_mark(Line *, uint16_t mark);
PyObject *as_text_generic(
    PyObject *args,
    void *container,
    get_line_func get_line,
    container_row_func *row_cells,
    index_type lines,
    ANSIBuf *ansibuf,
    bool add_trailing_newline,
    ansi_bidi_above_func *bidi_above,
    ansi_hyperlink_above_func *hyperlink_above,
    ansi_placements_func *placements,
    bool continues_previous);
bool colors_for_cell(Line *self, const ColorProfile *cp, index_type *x, color_type *fg, color_type *bg, bool *reversed);
