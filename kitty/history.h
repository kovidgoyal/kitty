/*
 * history.h
 * Copyright (C) 2024 Kovid Goyal <kovid at kovidgoyal.net>
 *
 * Distributed under terms of the GPL3 license.
 */

#pragma once

#include "line.h"

typedef struct {
    CPUCell *cpu_cells;
    LineAttrs *line_attrs;
    void *mem;
    size_t mmap_size;
} HistoryBufSegment;

typedef struct {
    void *ringbuf;
    size_t maximum_size;
    bool rewrap_needed;
    // The bidi record of the paragraph its text ends in, which the history lines continuing it continue, see
    // ansi_bidi_row_start()
    uint8_t bidi_open;
    // The hyperlink open at the end of its text, which the lines written after it continue. HYPERLINK_MAX_NUMBER, which
    // is the id of no hyperlink, when the hyperlink is no longer in the hyperlink pool, see
    // historybuf_remap_pagerhist_hyperlink()
    hyperlink_id_type active_hyperlink_id;
    // The cells of the last line written to it, of last_line_xnum cells, the row above the oldest line of the history, used to
    // write the multiline chars of which only some rows are present, see ANSILineState. NULL when there is no such line.
    CPUCell *last_line;
    index_type last_line_xnum;
} PagerHistoryBuf;


// A reader of the lines added to the history, such as a live scrollback
// pager, see historybuf_live_subscribe(). It is given each line once, in the
// order of their absolute line numbers, see num_pushed, as ANSI text with wrap
// markers, as the scrollback pager history has them.
typedef struct {
    id_type id;
    // The absolute line number of the next line to write for it. Can be beyond
    // the newest line, the lines before it are then not written to it.
    uint64_t next;
    // The cells of the next line before this were written already, see historybuf_live_renumber()
    index_type next_x;
    // The state at the end of the text written so far, see PagerHistoryBuf
    uint8_t bidi_open;
    hyperlink_id_type active_hyperlink_id;
    // The UTF-8 text not yet read, see historybuf_live_read()
    uint8_t *buf;
    size_t len, capacity;
    // Whether it was told of input since it was last read, see historybuf_live_wake()
    bool woken;
} HistoryLiveReader;

typedef struct {
    HistoryLiveReader *items;
    size_t count, capacity;
} HistoryLive;

typedef struct {
    PyObject_HEAD

        index_type xnum,
        ynum, num_segments;
    HistoryBufSegment *segments;
    PagerHistoryBuf *pagerhist;
    // NULL unless some reader of the lines added is present, so that there is
    // no cost when there is none, see HistoryLiveReader
    HistoryLive *live;
    Line *line;
    TextCache *text_cache;
    index_type start_of_data, count;
    // The number of lines pushed minus the number popped, so that the newest
    // line has the absolute line number num_pushed - 1, which does not change
    // while it is in the buffer.
    uint64_t num_pushed;
    // Some line added holds bidi bits, until the buffer is cleared. Set by the code adding such a line with
    // historybuf_note_bidi(), not by historybuf_add_line(), which the scroll path calls for every line
    bool bidi_stamped;
    // num_pushed at the last bidi walk of a view of history lines only, 0
    // once lines were removed, see bidi_map_paragraph()
    uint64_t bidi_walked;
    // Cache of bidi_history_line0_recorded(), keyed on the pushed and count fields and the screen height
    bool line0_recorded, line0_cache_valid;
    uint64_t line0_cache_pushed;
    index_type line0_cache_count, line0_cache_lines;
    // Render data for history lines being displayed, see historybuf_init_line_for_render()
    struct {
        RenderCell *cells;
        uint64_t *keys; // absolute line number + 1 of the line whose data is in each row, 0 if none
        index_type num_rows;
    } render_cache;
} HistoryBuf;


HistoryBuf *alloc_historybuf(unsigned int, unsigned int, unsigned int, TextCache *tc);

#ifdef __SSE2__
#include <emmintrin.h>
#endif
static inline void
historybuf_finish_writes(void) {
    // Lines are added to the history buffer with non-temporal stores, which
    // are weakly ordered. Order them before any later stores, so that they
    // are visible to other threads once later stores, such as the unlocking
    // of a mutex, are. Called once per parse pass, as fencing after every
    // line is costly. The thread that added the lines always sees them.
#ifdef __SSE2__
    _mm_sfence();
#endif
}
// Called by the code adding a line, see bidi_stamped
static inline void
historybuf_note_bidi(HistoryBuf *hb, LineAttrs a) {
    if (line_has_bidi_bits(a)) hb->bidi_stamped = true;
}

// The bidi record that the paragraph of the oldest line continues from the scrollback pager history, 0 for none
static inline uint8_t
historybuf_pagerhist_bidi_open(const HistoryBuf *hb) {
    return hb->pagerhist ? hb->pagerhist->bidi_open : 0;
}

// The hyperlink open at the end of the scrollback pager history, which the text of the oldest line, written after it,
// continues or closes, 0 for none. It is 0 too when the part of the pager history that is exported, all of it or, if
// upto_output_start, the part from its last command output start mark, does not contain the opening escape code of
// the link, so that the lines written after it open the link themselves. Like exporting the pager history, this can
// trim its start and rewrap it, replacing hb->pagerhist, so do not hold a pointer to it across this call.
hyperlink_id_type historybuf_pagerhist_hyperlink_open(HistoryBuf *hb, bool upto_output_start);

HistoryBuf *historybuf_alloc_for_rewrap(unsigned int columns, HistoryBuf *self);
void historybuf_finish_rewrap(HistoryBuf *dest, HistoryBuf *src);
void historybuf_fast_rewrap(HistoryBuf *dest, HistoryBuf *src, index_type count, bool steal);
index_type historybuf_next_dest_line(HistoryBuf *self, ANSIBuf *as_ansi_buf, Line *src_line, index_type dest_y, Line *dest_line, bool continued);
bool historybuf_is_line_continued(HistoryBuf *self, index_type lnum);
void historybuf_delete_newest_lines(HistoryBuf *self, index_type count);
void historybuf_delete_lines(HistoryBuf *self, index_type num_newer, index_type count);
// Live readers of the lines added, see HistoryLiveReader. The lines with
// absolute line numbers before num_pushed + skip are not written to the new
// reader. Returns 0 on failure to allocate.
id_type historybuf_live_subscribe(HistoryBuf *self, uint64_t skip);
void historybuf_live_unsubscribe(HistoryBuf *self, id_type id);
// The text written to the reader since the last call, with the lines added
// since, false if there is no such reader. screen_rows_given is set to the
// number of the rows at the top of the screen that the reader will not be
// given, as it was given them or is to skip them. placements are those of the
// images in the history, written in the lines they start in, see
// grman_pager_placements().
bool historybuf_live_read(
    HistoryBuf *self,
    id_type id,
    ANSIBuf *as_ansi_buf,
    const PagerPlacement *placements,
    size_t num_placements,
    const uint8_t **data,
    size_t *sz,
    index_type *screen_rows_given);
// Writes the lines not yet written to the readers, so that the lines can be
// removed or renumbered without being lost
void historybuf_live_flush(HistoryBuf *self, ANSIBuf *as_ansi_buf);
// Marks the readers as told of the input the screen got, returns whether one
// was not told since it was last read, so that it is told once per read.
bool historybuf_live_wake(HistoryBuf *self);
// After the lines were renumbered, the line that was numbered old_num_pushed
// is numbered new_num_pushed, the readers continue from there. When
// written_x is not zero the line before it, new_num_pushed - 1, has its cells
// before written_x from the lines the readers were given, the rest of it is
// still to be written to them.
void historybuf_live_renumber(HistoryBuf *self, uint64_t old_num_pushed, uint64_t new_num_pushed, index_type written_x);
void historybuf_remap_pagerhist_hyperlink(HistoryBuf *self, const hyperlink_id_type *map, size_t map_sz);
