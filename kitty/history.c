/*
 * history.c
 * Copyright (C) 2016 Kovid Goyal <kovid at kovidgoyal.net>
 *
 * Distributed under terms of the GPL3 license.
 */

#include "wcswidth.h"
#include "lineops.h"
#include "charsets.h"
#include "resize.h"
#include "strip-ansi.h"
#include <structmember.h>
#include <sys/mman.h>
#include "../3rdparty/ringbuf/ringbuf.h"

extern PyTypeObject Line_Type;
#define SEGMENT_SIZE 2048

static void
add_segment(HistoryBuf *self, index_type num) {
    self->segments = realloc(self->segments, sizeof(HistoryBufSegment) * (self->num_segments + num));
    if (self->segments == NULL) fatal("Out of memory allocating new history buffer segment");
    // Only CPUCells are stored, the style of cells is in their CPUCell and
    // render data for lines being displayed is in the render cache.
    const size_t cpu_cells_size = self->xnum * SEGMENT_SIZE * sizeof(CPUCell);
    const size_t segment_size = cpu_cells_size + SEGMENT_SIZE * sizeof(LineAttrs);
    if (num > SIZE_MAX / segment_size) fatal("History buffer segment allocation is too large");
    const size_t mmap_size = num * segment_size;
    // We use mmap to avoid fragmentation in libc malloc pool, see
    // https://github.com/kovidgoyal/kitty/pull/10254
    char *mem = mmap(NULL, mmap_size, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANON, -1, 0);
    if (mem == MAP_FAILED) fatal("Out of memory allocating new history buffer segment");
    char *needs_free = mem;
    for (HistoryBufSegment *s = self->segments + self->num_segments; s < self->segments + self->num_segments + num; s++, mem += segment_size) {
        s->cpu_cells = (CPUCell *)mem;
        s->line_attrs = (LineAttrs *)(((uint8_t *)s->cpu_cells) + cpu_cells_size);
        s->mem = NULL;
        s->mmap_size = 0;
    }
    self->segments[self->num_segments].mem = needs_free;
    self->segments[self->num_segments].mmap_size = mmap_size;
    self->num_segments += num;
}

static void
free_segment(HistoryBufSegment *s) {
    if (s->mem && munmap(s->mem, s->mmap_size) != 0) log_error("Failed to unmap history buffer segment: %s", strerror(errno));
    zero_at_ptr(s);
}

static index_type
segment_for(HistoryBuf *self, index_type y) {
    index_type seg_num = y / SEGMENT_SIZE;
    while (UNLIKELY(seg_num >= self->num_segments && SEGMENT_SIZE * self->num_segments < self->ynum)) add_segment(self, 1);
    if (UNLIKELY(seg_num >= self->num_segments)) fatal("Out of bounds access to history buffer line number: %u", y);
    return seg_num;
}

#define seg_ptr(which, stride)                             \
    {                                                      \
        index_type seg_num = segment_for(self, y);         \
        y -= seg_num * SEGMENT_SIZE;                       \
        return self->segments[seg_num].which + y * stride; \
    }

static CPUCell *
cpu_lineptr(HistoryBuf *self, index_type y) {
    seg_ptr(cpu_cells, self->xnum);
}


static LineAttrs *
attrptr(HistoryBuf *self, index_type y) {
    seg_ptr(line_attrs, 1);
}

static size_t
initial_pagerhist_ringbuf_sz(size_t pagerhist_sz) {
    return MIN(1024u * 1024u, pagerhist_sz);
}

static PagerHistoryBuf *
alloc_pagerhist(size_t pagerhist_sz) {
    PagerHistoryBuf *ph;
    if (!pagerhist_sz) return NULL;
    ph = calloc(1, sizeof(PagerHistoryBuf));
    if (!ph) return NULL;
    size_t sz = initial_pagerhist_ringbuf_sz(pagerhist_sz);
    ph->ringbuf = ringbuf_new(sz);
    if (!ph->ringbuf) {
        free(ph);
        return NULL;
    }
    ph->maximum_size = pagerhist_sz;
    return ph;
}

static void
pagerhist_forget_last_line(PagerHistoryBuf *ph) {
    free(ph->last_line);
    ph->last_line = NULL;
    ph->last_line_xnum = 0;
}

static void
pagerhist_remember_last_line(PagerHistoryBuf *ph, const CPUCell *cells, index_type xnum) {
    if (ph->last_line_xnum != xnum) {
        pagerhist_forget_last_line(ph);
        if (!(ph->last_line = malloc(sizeof(CPUCell) * xnum))) {
            // Without the line, the chars continuing from it in the history are written as parts
            log_error("Out of memory remembering the last line of the scrollback pager history");
            return;
        }
        ph->last_line_xnum = xnum;
    }
    memcpy(ph->last_line, cells, sizeof(CPUCell) * xnum);
}

static void
free_pagerhist(HistoryBuf *self) {
    if (self->pagerhist && self->pagerhist->ringbuf) ringbuf_free((ringbuf_t *)&self->pagerhist->ringbuf);
    if (self->pagerhist) pagerhist_forget_last_line(self->pagerhist);
    free(self->pagerhist);
    self->pagerhist = NULL;
}

static bool
pagerhist_extend(PagerHistoryBuf *ph, size_t minsz) {
    size_t buffer_size = ringbuf_capacity(ph->ringbuf);
    if (buffer_size >= ph->maximum_size) return false;
    size_t newsz = MIN(ph->maximum_size, buffer_size + MAX(1024u * 1024u, minsz));
    ringbuf_t newbuf = ringbuf_new(newsz);
    if (!newbuf) return false;
    size_t count = ringbuf_bytes_used(ph->ringbuf);
    if (count) ringbuf_copy(newbuf, ph->ringbuf, count);
    ringbuf_free((ringbuf_t *)&ph->ringbuf);
    ph->ringbuf = newbuf;
    return true;
}

static void
pagerhist_clear(HistoryBuf *self) {
    if (self->pagerhist) pagerhist_forget_last_line(self->pagerhist);
    if (self->pagerhist && self->pagerhist->ringbuf) {
        self->pagerhist->bidi_open = 0;
        self->pagerhist->active_hyperlink_id = 0;
        // there is nothing to rewrap, and what is written after it is at the current width
        self->pagerhist->rewrap_needed = false;
        ringbuf_reset(self->pagerhist->ringbuf);
        size_t rsz = initial_pagerhist_ringbuf_sz(self->pagerhist->maximum_size);
        void *rbuf = ringbuf_new(rsz);
        if (rbuf) {
            ringbuf_free((ringbuf_t *)&self->pagerhist->ringbuf);
            self->pagerhist->ringbuf = rbuf;
        }
    }
}

static HistoryBuf *
create_historybuf(PyTypeObject *type, unsigned int xnum, unsigned int ynum, unsigned int pagerhist_sz, TextCache *tc) {
    if (xnum == 0 || ynum == 0) {
        PyErr_SetString(PyExc_ValueError, "Cannot create an empty history buffer");
        return NULL;
    }
    HistoryBuf *self = (HistoryBuf *)type->tp_alloc(type, 0);
    if (self != NULL) {
        self->xnum = xnum;
        self->ynum = ynum;
        self->num_segments = 0;
        add_segment(self, 1);
        self->text_cache = tc_incref(tc);
        self->line = alloc_line(self->text_cache);
        self->line->xnum = xnum;
        self->pagerhist = alloc_pagerhist(pagerhist_sz);
    }
    return self;
}

static PyObject *
new_history_object(PyTypeObject *type, PyObject *args, PyObject UNUSED *kwds) {
    unsigned int xnum = 1, ynum = 1, pagerhist_sz = 0;
    if (!PyArg_ParseTuple(args, "II|I", &ynum, &xnum, &pagerhist_sz)) return NULL;
    TextCache *tc = tc_alloc();
    if (!tc) return PyErr_NoMemory();
    HistoryBuf *ans = create_historybuf(type, xnum, ynum, pagerhist_sz, tc);
    tc_decref(tc);
    return (PyObject *)ans;
}

static void free_live(HistoryBuf *self);

static void
dealloc(HistoryBuf *self) {
    Py_CLEAR(self->line);
    for (size_t i = 0; i < self->num_segments; i++) free_segment(self->segments + i);
    free(self->segments);
    free(self->render_cache.cells);
    free(self->render_cache.keys);
    free_pagerhist(self);
    free_live(self);
    tc_decref(self->text_cache);
    Py_TYPE(self)->tp_free((PyObject *)self);
}

static index_type
index_of(HistoryBuf *self, index_type lnum) {
    // The index (buffer position) of the line with line number lnum
    // This is reverse indexing, i.e. lnum = 0 corresponds to the *last* line in the buffer.
    if (self->count == 0) return 0;
    index_type idx = self->count - 1 - MIN(self->count - 1, lnum);
    return (self->start_of_data + idx) % self->ynum;
}

static bool
hb_line_is_continued(HistoryBuf *self, index_type num) {
    if (num == self->start_of_data) {
        size_t sz;
        if (self->pagerhist && self->pagerhist->ringbuf && (sz = ringbuf_bytes_used(self->pagerhist->ringbuf)) > 0) {
            size_t pos = ringbuf_findchr(self->pagerhist->ringbuf, '\n', sz - 1);
            if (pos >= sz) return true; // ringbuf does not end with a newline
        }
        return false;
    }
    return cpu_lineptr(self, (num + self->ynum - 1) % self->ynum)[self->xnum - 1].next_char_was_wrapped;
}

static void
init_line(HistoryBuf *self, index_type num, Line *l) {
    // Initialize the line l, setting its pointer to the offsets for the line at index (buffer position) num
    l->cpu_cells = cpu_lineptr(self, num);
    l->render_cells = NULL;
    l->attrs = *attrptr(self, num);
}

void
historybuf_init_line(HistoryBuf *self, index_type lnum, Line *l) {
    init_line(self, index_of(self, lnum), l);
}

void
historybuf_invalidate_render_cache(HistoryBuf *self) {
    if (self->render_cache.keys) memset(self->render_cache.keys, 0, self->render_cache.num_rows * sizeof(self->render_cache.keys[0]));
}

void
historybuf_clear_marks(HistoryBuf *self) {
    const size_t num = (size_t)self->render_cache.num_rows * self->xnum;
    for (size_t i = 0; i < num; i++) self->render_cache.cells[i].mark = 0;
}

bool
historybuf_init_line_for_render(HistoryBuf *self, index_type lnum, Line *l, index_type num_rows) {
    // Initialize l with render data from the render cache, which has room for
    // num_rows lines. Returns true if the render data is not for this line and
    // so the line must be rendered. The render data must also be re-computed
    // if the line is dirty, as when its contents change it is marked dirty.
    num_rows = MAX(1u, num_rows);
    if (num_rows != self->render_cache.num_rows) {
        free(self->render_cache.cells);
        free(self->render_cache.keys);
        self->render_cache.cells = calloc((size_t)num_rows * self->xnum, sizeof(RenderCell));
        self->render_cache.keys = calloc(num_rows, sizeof(self->render_cache.keys[0]));
        if (!self->render_cache.cells || !self->render_cache.keys) fatal("Out of memory allocating history render cache");
        self->render_cache.num_rows = num_rows;
    }
    init_line(self, index_of(self, lnum), l);
    // The lines on screen have consecutive absolute line numbers and so map
    // to distinct rows and do not evict each other. If a line is removed and
    // another pushed with the same absolute line number, it is marked dirty.
    const uint64_t key = self->num_pushed - MIN(self->num_pushed, (uint64_t)lnum);
    const index_type row = key % num_rows;
    l->render_cells = self->render_cache.cells + (size_t)row * self->xnum;
    if (self->render_cache.keys[row] == key) return false;
    self->render_cache.keys[row] = key;
    return true;
}

bool
historybuf_is_line_continued(HistoryBuf *self, index_type lnum) {
    return hb_line_is_continued(self, index_of(self, lnum));
}

bool
history_buf_endswith_wrap(HistoryBuf *self) {
    return cpu_lineptr(self, index_of(self, 0))[self->xnum - 1].next_char_was_wrapped;
}

CPUCell *
historybuf_cpu_cells(HistoryBuf *self, index_type lnum) {
    return cpu_lineptr(self, index_of(self, lnum));
}

LineAttrs *
historybuf_attrs(HistoryBuf *self, index_type lnum) {
    return attrptr(self, index_of(self, lnum));
}

void
historybuf_mark_line_clean(HistoryBuf *self, index_type y) {
    attrptr(self, index_of(self, y))->has_dirty_text = false;
}

void
historybuf_mark_line_dirty(HistoryBuf *self, index_type y) {
    attrptr(self, index_of(self, y))->has_dirty_text = true;
}

void
historybuf_set_line_has_image_placeholders(HistoryBuf *self, index_type y, bool val) {
    attrptr(self, index_of(self, y))->has_image_placeholders = val;
}

// The lines about to be removed or renumbered are written to the live readers first, so that they get them
static void
live_flush_before_change(HistoryBuf *self) {
    if (LIKELY(!self->live)) return;
    RAII_ANSIBuf(buf);
    historybuf_live_flush(self, &buf);
}

void
historybuf_clear(HistoryBuf *self) {
    live_flush_before_change(self);
    pagerhist_clear(self);
    self->count = 0;
    self->start_of_data = 0;
    for (size_t i = 0; i < self->num_segments; i++) free_segment(self->segments + i);
    free(self->segments);
    self->segments = NULL;
    self->num_segments = 0;
    add_segment(self, 1);
    historybuf_invalidate_render_cache(self);
    self->bidi_stamped = false;
    self->line0_cache_valid = false;
}

static bool
pagerhist_write_bytes(PagerHistoryBuf *ph, const uint8_t *buf, size_t sz) {
    if (sz > ph->maximum_size) return false;
    if (!sz) return true;
    size_t space_in_ringbuf = ringbuf_bytes_free(ph->ringbuf);
    if (sz > space_in_ringbuf) pagerhist_extend(ph, sz);
    ringbuf_memcpy_into(ph->ringbuf, buf, sz);
    return true;
}

static bool
pagerhist_ensure_start_is_valid_utf8(PagerHistoryBuf *ph) {
    uint8_t scratch[8];
    size_t num = ringbuf_memcpy_from(scratch, ph->ringbuf, arraysz(scratch));
    uint32_t codep;
    UTF8State state = UTF8_ACCEPT;
    size_t count = 0;
    size_t last_reject_at = 0;
    while (count < num) {
        decode_utf8(&state, &codep, scratch[count++]);
        if (state == UTF8_ACCEPT) break;
        if (state == UTF8_REJECT) {
            state = UTF8_ACCEPT;
            last_reject_at = count;
        }
    }
    if (last_reject_at) {
        ringbuf_memmove_from(scratch, ph->ringbuf, last_reject_at);
        return true;
    }
    return false;
}

static bool
pagerhist_write_ucs4(PagerHistoryBuf *ph, const Py_UCS4 *buf, size_t sz) {
    uint8_t scratch[4];
    for (size_t i = 0; i < sz; i++) {
        unsigned int num = encode_utf8(buf[i], (char *)scratch);
        if (!pagerhist_write_bytes(ph, scratch, num)) return false;
    }
    return true;
}

CPUCell *
historybuf_pagerhist_last_line(HistoryBuf *self, index_type *num) {
    // The cells of the last line written to the pager history, if any
    PagerHistoryBuf *ph = self->pagerhist;
    if (!ph || !ph->last_line) return NULL;
    *num = ph->last_line_xnum;
    return ph->last_line;
}

bool
historybuf_row_cells(HistoryBuf *self, int64_t lnum, const CPUCell **cells) {
    // The cells of the line with line number lnum, see container_row_func.
    // The rows below the newest line, on the screen, are not known. The row
    // above the oldest line is the last line written to the pager history.
    if (lnum < 0) return false;
    if (lnum < (int64_t)self->count) *cells = historybuf_cpu_cells(self, (index_type)lnum);
    else {
        const PagerHistoryBuf *ph = self->pagerhist;
        *cells = lnum == (int64_t)self->count && ph && ph->last_line && ph->last_line_xnum == self->xnum ? ph->last_line : NULL;
    }
    return true;
}

// The rows around a line being written as ANSI, see ANSILineState, lnum is the line number of the line
typedef struct HistoryNeighbourRows {
    HistoryBuf *historybuf;
    index_type lnum;
} HistoryNeighbourRows;

static bool
history_neighbour_row(void *ctx, int dy, const CPUCell **cells) {
    const HistoryNeighbourRows *r = ctx;
    // line numbers count from the newest line, so the rows below have smaller ones
    return historybuf_row_cells(r->historybuf, (int64_t)r->lnum - dy, cells);
}

// Writes the line with line number lnum to as_ansi_buf as ANSI text, continuing the text written before it, at the end
// of which the bidi record *bidi_open and the hyperlink active_hyperlink_id are open. Sets *bidi_open and
// as_ansi_buf->active_hyperlink_id to those open at its end. Returns whether the line continues on the next one.
static bool
history_line_as_ansi(
    HistoryBuf *self,
    index_type lnum,
    index_type start_x,
    ANSIBuf *as_ansi_buf,
    uint8_t *bidi_open,
    hyperlink_id_type active_hyperlink_id,
    Line *l,
    const PagerPlacement *placements,
    size_t num_placements) {
    l->xnum = self->xnum;
    l->text_cache = self->text_cache;
    init_line(self, index_of(self, lnum), l);
    HistoryNeighbourRows neighbours = {.historybuf = self, .lnum = lnum};
    ANSILineState s = {
        .output_buf = as_ansi_buf,
        .bidi_open = *bidi_open,
        .neighbour_row = history_neighbour_row,
        .neighbour_row_ctx = &neighbours,
        .placements = placements,
        .num_placements = num_placements};
    // the placements in the cells written before are not written again
    while (s.num_placements && s.placements->column < start_x) {
        s.placements++;
        s.num_placements--;
    }
    as_ansi_buf->len = 0;
    as_ansi_buf->active_hyperlink_id = active_hyperlink_id;
    const bool continued = l->cpu_cells[l->xnum - 1].next_char_was_wrapped;
    ansi_bidi_row_start(&s, l);
    if (!start_x && !num_placements) {
        int tab_dy;
        index_type tab_x;
        start_x = cells_of_tab_from_lines_above(l, history_neighbour_row, &neighbours, &tab_dy, &tab_x);
    }
    line_as_ansi(l, &s, MIN(start_x, l->xnum), l->xnum, 0, true);
    ansi_bidi_row_end(&s, continued);
    *bidi_open = s.bidi_open;
    return continued;
}

static void
pagerhist_push(HistoryBuf *self, ANSIBuf *as_ansi_buf) {
    PagerHistoryBuf *ph = self->pagerhist;
    if (!ph) return;
    Line l = {0};
    uint8_t bidi_open = ph->bidi_open;
    // the oldest line
    const bool continued = history_line_as_ansi(self, self->count - 1, 0, as_ansi_buf, &bidi_open, ph->active_hyperlink_id, &l, NULL, 0);
    pagerhist_write_bytes(ph, (const uint8_t *)"\x1b[m", 3);
    if (pagerhist_write_ucs4(ph, as_ansi_buf->buf, as_ansi_buf->len)) {
        ph->active_hyperlink_id = as_ansi_buf->active_hyperlink_id;
        pagerhist_remember_last_line(ph, l.cpu_cells, l.xnum);
        ph->bidi_open = bidi_open;
        char line_end[2];
        size_t num = 0;
        line_end[num++] = '\r';
        if (!continued) line_end[num++] = '\n';
        pagerhist_write_bytes(ph, (const uint8_t *)line_end, num);
    } else pagerhist_forget_last_line(ph); // the line is not in it
}

// Called when the history becomes empty: no history line is left to continue the paragraph the scrollback pager history ends
// in, and the serializers of the screen do not look up its record, so its controls are reset where its text ends
static void
pagerhist_close_bidi_if_history_empty(HistoryBuf *self) {
    PagerHistoryBuf *ph = self->pagerhist;
    if (self->count || !ph || !ph->bidi_open) return;
    ANSIBuf buf = {0};
    ANSILineState s = {.output_buf = &buf, .bidi_open = ph->bidi_open};
    ansi_bidi_close(&s);
    if (pagerhist_write_ucs4(ph, buf.buf, buf.len)) ph->bidi_open = 0;
    free(buf.buf);
}

// Live readers {{{

static bool
live_reader_ensure_space(HistoryLiveReader *r, size_t extra) {
    if (r->len + extra <= r->capacity) return true;
    size_t cap = MAX(r->capacity * 2, r->len + extra);
    cap = MAX(cap, (size_t)4096);
    uint8_t *buf = realloc(r->buf, cap);
    if (!buf) return false;
    r->buf = buf;
    r->capacity = cap;
    return true;
}

// Writes the line with line number lnum to the reader, as pagerhist_push()
// writes the lines to the pager history, with the placements of the images
// that start in it. The line is skipped if there is no memory for it.
static void
live_reader_write_line(HistoryBuf *self, HistoryLiveReader *r, index_type lnum, ANSIBuf *as_ansi_buf, const PagerPlacement *placements, size_t num_placements) {
    Line l = {0};
    uint8_t bidi_open = r->bidi_open;
    const bool continued = history_line_as_ansi(self, lnum, r->next_x, as_ansi_buf, &bidi_open, r->active_hyperlink_id, &l, placements, num_placements);
    r->next_x = 0;
    // a code point is at most 4 bytes of UTF-8
    if (!live_reader_ensure_space(r, 3 + (size_t)as_ansi_buf->len * 4 + 2)) return;
    memcpy(r->buf + r->len, "\x1b[m", 3);
    r->len += 3;
    for (size_t i = 0; i < as_ansi_buf->len; i++) r->len += encode_utf8(as_ansi_buf->buf[i], (char *)r->buf + r->len);
    r->buf[r->len++] = '\r';
    if (!continued) r->buf[r->len++] = '\n';
    r->bidi_open = bidi_open;
    r->active_hyperlink_id = as_ansi_buf->active_hyperlink_id;
}

// Writes the lines not yet written to the reader, the lines no longer in the
// history are skipped, which only happens when there was no memory for them.
// placements are those of the images in the history, sorted by row, the
// newest line being row -1, see grman_pager_placements().
static void
live_reader_flush(HistoryBuf *self, HistoryLiveReader *r, ANSIBuf *as_ansi_buf, const PagerPlacement *placements, size_t num_placements) {
    const uint64_t oldest = self->num_pushed - self->count;
    if (r->next < oldest) {
        r->next = oldest;
        r->next_x = 0;
    }
    size_t next_placement = 0;
    for (; r->next < self->num_pushed; r->next++) {
        const index_type lnum = (index_type)(self->num_pushed - 1 - r->next);
        const PagerPlacement *p = NULL;
        size_t num = 0;
        if (UNLIKELY(num_placements)) {
            const int32_t row = -(int32_t)lnum - 1;
            while (next_placement < num_placements && placements[next_placement].row < row) next_placement++;
            p = placements + next_placement;
            for (; next_placement < num_placements && placements[next_placement].row == row; next_placement++) num++;
        }
        live_reader_write_line(self, r, lnum, as_ansi_buf, p, num);
    }
}

// Called before the oldest line, with absolute line number oldest, is removed
// to make room for a new one
static void
live_oldest_line_evicted(HistoryBuf *self, ANSIBuf *as_ansi_buf) {
    const uint64_t oldest = self->num_pushed - self->count;
    for (size_t i = 0; i < self->live->count; i++) {
        HistoryLiveReader *r = self->live->items + i;
        if (r->next == oldest) {
            live_reader_write_line(self, r, self->count - 1, as_ansi_buf, NULL, 0);
            r->next++;
        }
    }
}

id_type
historybuf_live_subscribe(HistoryBuf *self, uint64_t skip) {
    static id_type id_counter = 0;
    if (!self->live && !(self->live = calloc(1, sizeof(HistoryLive)))) return 0;
    HistoryLive *live = self->live;
    if (live->count >= live->capacity) {
        size_t cap = MAX(4u, live->capacity * 2);
        HistoryLiveReader *items = realloc(live->items, cap * sizeof(items[0]));
        if (!items) return 0;
        live->items = items;
        live->capacity = cap;
    }
    HistoryLiveReader *r = live->items + live->count++;
    zero_at_ptr(r);
    r->id = ++id_counter;
    r->next = self->num_pushed + skip;
    return r->id;
}

static void
free_live(HistoryBuf *self) {
    if (!self->live) return;
    for (size_t i = 0; i < self->live->count; i++) free(self->live->items[i].buf);
    free(self->live->items);
    free(self->live);
    self->live = NULL;
}

void
historybuf_live_unsubscribe(HistoryBuf *self, id_type id) {
    HistoryLive *live = self->live;
    if (!live) return;
    for (size_t i = 0; i < live->count; i++) {
        if (live->items[i].id == id) {
            free(live->items[i].buf);
            remove_i_from_array(live->items, i, live->count);
            break;
        }
    }
    // with no readers left no cost is paid for adding lines
    if (!live->count) free_live(self);
}

bool
historybuf_live_read(
    HistoryBuf *self,
    id_type id,
    ANSIBuf *as_ansi_buf,
    const PagerPlacement *placements,
    size_t num_placements,
    const uint8_t **data,
    size_t *sz,
    index_type *screen_rows_given) {
    if (!self->live) return false;
    for (size_t i = 0; i < self->live->count; i++) {
        HistoryLiveReader *r = self->live->items + i;
        if (r->id == id) {
            live_reader_flush(self, r, as_ansi_buf, placements, num_placements);
            // The text read ends with no hyperlink open, as the text written
            // after it, such as the rows of the screen, does not continue it,
            // the next line opens it again
            static const char close_hyperlink[] = "\x1b]8;;\x1b\\";
            if (r->active_hyperlink_id && live_reader_ensure_space(r, sizeof(close_hyperlink) - 1)) {
                memcpy(r->buf + r->len, close_hyperlink, sizeof(close_hyperlink) - 1);
                r->len += sizeof(close_hyperlink) - 1;
                r->active_hyperlink_id = 0;
            }
            *screen_rows_given = (index_type)(r->next > self->num_pushed ? MIN(r->next - self->num_pushed, (uint64_t)UINT32_MAX) : 0);
            *data = r->buf;
            *sz = r->len;
            // the caller copies the data before the history changes
            r->len = 0;
            r->woken = false;
            return true;
        }
    }
    return false;
}

bool
historybuf_live_wake(HistoryBuf *self) {
    bool ans = false;
    if (!self->live) return ans;
    for (size_t i = 0; i < self->live->count; i++) {
        HistoryLiveReader *r = self->live->items + i;
        if (!r->woken) ans = r->woken = true;
    }
    return ans;
}

void
historybuf_live_flush(HistoryBuf *self, ANSIBuf *as_ansi_buf) {
    if (!self->live) return;
    for (size_t i = 0; i < self->live->count; i++) live_reader_flush(self, self->live->items + i, as_ansi_buf, NULL, 0);
}

void
historybuf_live_renumber(HistoryBuf *self, uint64_t old_num_pushed, uint64_t new_num_pushed, index_type written_x) {
    if (!self->live) return;
    for (size_t i = 0; i < self->live->count; i++) {
        HistoryLiveReader *r = self->live->items + i;
        r->next_x = 0;
        // the lines of the screen it skips, below the history, stay skipped
        if (r->next > old_num_pushed) r->next = new_num_pushed + (r->next - old_num_pushed);
        else if (written_x && new_num_pushed) {
            r->next = new_num_pushed - 1;
            r->next_x = written_x;
        } else r->next = new_num_pushed;
    }
}
// }}}

static index_type
historybuf_push(HistoryBuf *self, ANSIBuf *as_ansi_buf, bool *needs_clear) {
    index_type idx = (self->start_of_data + self->count) % self->ynum;
    if (self->count == self->ynum) {
        if (UNLIKELY(self->live)) live_oldest_line_evicted(self, as_ansi_buf);
        self->num_pushed++;
        pagerhist_push(self, as_ansi_buf);
        self->start_of_data = (self->start_of_data + 1) % self->ynum;
        *needs_clear = true;
    } else {
        self->num_pushed++;
        self->count++;
        *needs_clear = false;
    }
    return idx;
}

#ifdef __SSE2__
#include <emmintrin.h>
#endif

static void
copy_cells_to_history(CPUCell *dest, const CPUCell *src, index_type num) {
    // The history buffer is typically much larger than the CPU cache and lines
    // added to it are not read again soon, so the cells are written with non
    // temporal stores where available. Normal stores to it stall acquiring
    // ownership of the destination cache lines, filling the store buffer, and
    // stalling the parsing and drawing of the next line, see benchmark.py.
    // Non temporal stores are only fast when they write whole cache lines, so
    // the partial cache lines at either end are written with normal stores.
    uint8_t *d = (uint8_t *)dest;
    const uint8_t *s = (const uint8_t *)src;
    size_t n = (size_t)num * sizeof(CPUCell);
#ifdef __SSE2__
    enum { CACHE_LINE = 64 };
    const size_t head = (CACHE_LINE - ((uintptr_t)d & (CACHE_LINE - 1))) & (CACHE_LINE - 1);
    if (n >= head + CACHE_LINE) {
        memcpy(d, s, head);
        d += head;
        s += head;
        n -= head;
        // The stores are made visible to other threads by historybuf_finish_writes()
        for (; n >= CACHE_LINE; n -= CACHE_LINE, d += CACHE_LINE, s += CACHE_LINE) {
            for (unsigned i = 0; i < CACHE_LINE; i += 16) _mm_stream_si128((__m128i *)(d + i), _mm_loadu_si128((const __m128i *)(s + i)));
        }
    }
#endif
    memcpy(d, s, n);
}

// On Apple Silicon prefetching is slower than plain stores, which are faster
// than non temporal stores there too, see benchmark.py scrollback
#if !defined(__SSE2__) && !(defined(__APPLE__) && defined(__aarch64__))
#define PREFETCH_HISTORY_LINES 1
#else
#define PREFETCH_HISTORY_LINES 0
#endif

#if PREFETCH_HISTORY_LINES
static void
prefetch_line_for_write(HistoryBuf *self, index_type y) {
    // The history buffer is typically much larger than the CPU cache, so the
    // line copy in historybuf_add_line() stalls acquiring ownership of the
    // destination cache lines. Prefetching the slot that the next call will
    // write to overlaps those misses with the parsing/drawing of the next
    // line, speeding up bulk text throughput by ~35% (see benchmark.py).
    if (y / SEGMENT_SIZE >= self->num_segments) return; // must not trigger segment allocation
    const char *cpu = (const char *)cpu_lineptr(self, y);
    const size_t cache_line_sz = 64;
    for (size_t i = 0; i < self->xnum * sizeof(CPUCell); i += cache_line_sz) __builtin_prefetch(cpu + i, 1, 0);
}
#endif

void
historybuf_add_line(HistoryBuf *self, const Line *line, ANSIBuf *as_ansi_buf) {
    bool needs_clear;
    index_type idx = historybuf_push(self, as_ansi_buf, &needs_clear);
    init_line(self, idx, self->line);
    copy_cells_to_history(self->line->cpu_cells, line->cpu_cells, MIN(line->xnum, self->line->xnum));
    LineAttrs *attrs = attrptr(self, idx);
    *attrs = line->attrs;
    // the render data of the line is not stored, so it must be rendered if displayed
    attrs->has_dirty_text = true;
#if PREFETCH_HISTORY_LINES
    prefetch_line_for_write(self, (self->start_of_data + self->count) % self->ynum);
#endif
}

bool
historybuf_pop_line(HistoryBuf *self, Line *line) {
    if (self->count <= 0) return false;
    index_type idx = (self->start_of_data + self->count - 1) % self->ynum;
    init_line(self, idx, line);
    self->count--;
    self->num_pushed--;
    self->bidi_walked = 0;
    self->line0_cache_valid = false;
    pagerhist_close_bidi_if_history_empty(self);
    return true;
}

static void
clear_multicell_cell(HistoryBuf *self, index_type lnum, index_type x) {
    const index_type idx = index_of(self, lnum);
    init_line(self, idx, self->line);
    CPUCell *c = self->line->cpu_cells + x;
    cell_set_char(c, 0);
    cell_clear_multicell(c);
    attrptr(self, idx)->has_dirty_text = true;
}

void
historybuf_delete_newest_lines(HistoryBuf *self, index_type count) {
    if (!count) return;
    count = MIN(self->count, count);
    live_flush_before_change(self);
    historybuf_live_renumber(self, self->num_pushed, self->num_pushed - count, 0);
    // With no lines left, the last line of the pager history no longer adjoins the lines added after
    if (count >= self->count && self->pagerhist) pagerhist_forget_last_line(self->pagerhist);
    self->num_pushed -= count;
    self->bidi_walked = 0;
    self->line0_cache_valid = false;
    self->count -= count - 1;
    // now nuke multi cell chars that overlap onto the last line
    index_type idx = (self->start_of_data + self->count - 1) % self->ynum;
    init_line(self, idx, self->line);
    CPUCell *cells = self->line->cpu_cells;
    self->count--;
    for (index_type x = 0; x < self->line->xnum; x++) {
        const CPUCell c = cells[x];
        if (c.is_multicell && c.y) {
            // the rows above, stopping at the first that does not continue the char, as it may be partial or torn
            for (index_type lnum = 0; lnum < c.y && lnum < self->count; lnum++) {
                if (!continues_multicell_char(cpu_lineptr(self, index_of(self, lnum)) + x, &c, c.y - 1 - lnum)) break;
                clear_multicell_cell(self, lnum, x);
            }
        }
    }
    pagerhist_close_bidi_if_history_empty(self);
}

void
historybuf_delete_lines(HistoryBuf *self, index_type num_newer, index_type count) {
    // Delete count lines that have num_newer more recently added lines after
    // them, i.e. the lines with line numbers [num_newer, num_newer + count),
    // moving the num_newer lines up to take their place.
    if (!count || num_newer >= self->count) return;
    count = MIN(count, self->count - num_newer);
    live_flush_before_change(self);
    historybuf_live_renumber(self, self->num_pushed, self->num_pushed - count, 0);
    const index_type oldest_deleted = num_newer + count - 1;
    // The last line of the pager history no longer adjoins the oldest line when it is deleted
    if (oldest_deleted + 1 >= self->count && self->pagerhist) pagerhist_forget_last_line(self->pagerhist);
    // Remove the parts of multicell chars that are cut by the deletion: those
    // that start above the deleted lines and extend into them...
    init_line(self, index_of(self, oldest_deleted), self->line);
    for (index_type x = 0; x < self->xnum; x++) {
        const CPUCell c = self->line->cpu_cells[x];
        if (c.is_multicell && c.y) {
            const index_type limit = MIN(oldest_deleted + c.y + 1, self->count);
            for (index_type lnum = oldest_deleted + 1; lnum < limit; lnum++) {
                // stop at the first row that does not continue the char, as it may be partial or torn
                if (!continues_multicell_char(cpu_lineptr(self, index_of(self, lnum)) + x, &c, c.y - (lnum - oldest_deleted))) break;
                clear_multicell_cell(self, lnum, x);
            }
            init_line(self, index_of(self, oldest_deleted), self->line);
        }
    }
    // ...and those that start in or above the deleted lines and extend below them
    for (index_type below = 0; below < num_newer; below++) {
        const index_type lnum = num_newer - 1 - below;
        init_line(self, index_of(self, lnum), self->line);
        bool found = false;
        for (index_type x = 0; x < self->xnum; x++) {
            const CPUCell c = self->line->cpu_cells[x];
            if (c.is_multicell && c.y > below) {
                found = true;
                clear_multicell_cell(self, lnum, x);
                init_line(self, index_of(self, lnum), self->line);
            }
        }
        if (!found) break; // a multicell char cannot skip a line
    }
    // Move the newer lines up, oldest first so that no source is overwritten before it is copied
    for (index_type i = num_newer; i-- > 0;) {
        const index_type src = index_of(self, i), dest = index_of(self, i + count);
        memcpy(cpu_lineptr(self, dest), cpu_lineptr(self, src), sizeof(CPUCell) * self->xnum);
        *attrptr(self, dest) = *attrptr(self, src);
        attrptr(self, dest)->has_dirty_text = true;
    }
    self->count -= count;
    // Lines older than the deleted ones keep their absolute line numbers and
    // so their render cache rows, the moved newer lines are marked dirty above.
    self->num_pushed -= count;
    self->bidi_walked = 0;
    self->line0_cache_valid = false;
    pagerhist_close_bidi_if_history_empty(self);
}

static PyObject *
line(HistoryBuf *self, PyObject *val) {
#define line_doc "Return the line with line number val. This buffer grows upwards, i.e. 0 is the most recently added line"
    if (self->count == 0) {
        PyErr_SetString(PyExc_IndexError, "This buffer is empty");
        return NULL;
    }
    index_type lnum = PyLong_AsUnsignedLong(val);
    if (lnum >= self->count) {
        PyErr_SetString(PyExc_IndexError, "Out of bounds");
        return NULL;
    }
    init_line(self, index_of(self, lnum), self->line);
    Py_INCREF(self->line);
    return (PyObject *)self->line;
}

static PyObject *
__str__(HistoryBuf *self) {
    PyObject *lines = PyTuple_New(self->count);
    if (lines == NULL) return PyErr_NoMemory();
    RAII_ANSIBuf(buf);
    for (index_type i = 0; i < self->count; i++) {
        init_line(self, index_of(self, i), self->line);
        PyObject *t = line_as_unicode(self->line, false, &buf);
        if (t == NULL) {
            Py_CLEAR(lines);
            return NULL;
        }
        PyTuple_SET_ITEM(lines, i, t);
    }
    PyObject *sep = PyUnicode_FromString("\n");
    PyObject *ans = PyUnicode_Join(sep, lines);
    Py_CLEAR(lines);
    Py_CLEAR(sep);
    return ans;
}

static PyObject *
push(HistoryBuf *self, PyObject *args) {
#define push_doc "Push a line into this buffer, removing the oldest line, if necessary"
    Line *line;
    if (!PyArg_ParseTuple(args, "O!", &Line_Type, &line)) return NULL;
    if (!line_styles_are_valid(line)) return NULL;
    ANSIBuf as_ansi_buf = {0};
    historybuf_add_line(self, line, &as_ansi_buf);
    historybuf_note_bidi(self, line->attrs);
    free(as_ansi_buf.buf);
    if (line->text_cache != self->text_cache) {
        historybuf_init_line(self, 0, self->line);
        remap_style_idx_range(tc_style_table(self->text_cache), tc_style_table(line->text_cache), self->line->cpu_cells, self->line->xnum);
    }
    Py_RETURN_NONE;
}

static PyObject *
as_ansi(HistoryBuf *self, PyObject *callback) {
#define as_ansi_doc "as_ansi(callback) -> The contents of this buffer as ANSI escaped text. callback is called with each successive line."
    Line l = {.xnum = self->xnum, .text_cache = self->text_cache};
    ANSIBuf output = {0};
    HistoryNeighbourRows neighbours = {.historybuf = self};
    ANSILineState s = {.output_buf = &output, .neighbour_row = history_neighbour_row, .neighbour_row_ctx = &neighbours};
    ansi_bidi_continue(&s, historybuf_pagerhist_bidi_open(self), false);
    // oldest first, so line number count - 1 first
    for (unsigned int i = 0; i < self->count; i++) {
        init_line(self, index_of(self, self->count - 1 - i), &l);
        neighbours.lnum = self->count - 1 - i;
        output.len = 0;
        const bool continued = l.cpu_cells[l.xnum - 1].next_char_was_wrapped;
        ansi_bidi_row_start(&s, &l);
        line_as_ansi(&l, &s, 0, l.xnum, 0, true);
        ansi_bidi_row_end(&s, continued && i + 1 < self->count);
        if (!continued) {
            ensure_space_for(&output, buf, Py_UCS4, output.len + 1, capacity, 2048, false);
            output.buf[output.len++] = '\n';
        }
        PyObject *ans = PyUnicode_FromKindAndData(PyUnicode_4BYTE_KIND, output.buf, output.len);
        if (ans == NULL) {
            PyErr_NoMemory();
            goto end;
        }
        PyObject *ret = PyObject_CallFunctionObjArgs(callback, ans, NULL);
        Py_CLEAR(ans);
        if (ret == NULL) goto end;
        Py_CLEAR(ret);
    }
end:
    free(output.buf);
    if (PyErr_Occurred()) return NULL;
    Py_RETURN_NONE;
}

static char_type
pagerhist_remove_char(PagerHistoryBuf *ph, unsigned *count, uint8_t record[8]) {
    uint32_t codep;
    UTF8State state = UTF8_ACCEPT;
    *count = 0;
    size_t num = ringbuf_bytes_used(ph->ringbuf);
    while (num--) {
        record[*count] = ringbuf_move_char(ph->ringbuf);
        decode_utf8(&state, &codep, record[*count]);
        *count += 1;
        if (state == UTF8_REJECT) {
            codep = 0;
            break;
        }
        if (state == UTF8_ACCEPT) break;
    }
    return codep;
}

void
historybuf_remap_pagerhist_hyperlink(HistoryBuf *self, const hyperlink_id_type *map, size_t map_sz) {
    // The garbage collection of the hyperlink pool renumbers the hyperlinks of the cells, the hyperlink open at the end
    // of the pager history must follow, otherwise its old id can be that of another hyperlink, which the line written
    // next would then not open. A hyperlink no cell has is dropped from the pool while it is still open in the pager
    // history, it gets an id no hyperlink has, so that the line written next closes it or opens its own.
    PagerHistoryBuf *ph = self->pagerhist;
    if (!ph || !ph->active_hyperlink_id) return;
    const hyperlink_id_type new_id = ph->active_hyperlink_id < map_sz ? map[ph->active_hyperlink_id] : 0;
    ph->active_hyperlink_id = new_id ? new_id : HYPERLINK_MAX_NUMBER;
}

static void
pagerhist_rewrap_to(HistoryBuf *self, index_type cells_in_line) {
    PagerHistoryBuf *ph = self->pagerhist;
    if (!ph->ringbuf || !ringbuf_bytes_used(ph->ringbuf)) return;
    PagerHistoryBuf *nph = calloc(1, sizeof(PagerHistoryBuf));
    if (!nph) return;
    nph->maximum_size = ph->maximum_size;
    nph->bidi_open = ph->bidi_open;
    nph->active_hyperlink_id = ph->active_hyperlink_id;
    nph->ringbuf = ringbuf_new(MIN(ph->maximum_size, ringbuf_capacity(ph->ringbuf) + 4096));
    if (!nph->ringbuf) {
        free(nph);
        return;
    }
    ssize_t ch_width = 0;
    unsigned count;
    uint8_t record[8];
    index_type num_in_current_line = 0;
    char_type ch;
    WCSState wcs_state;
    initialize_wcs_state(&wcs_state);

#define WRITE_CHAR()                                                                                      \
    {                                                                                                     \
        /* a char added to the previous cell, such as a spacing mark, must not be wrapped away from it */ \
        if (num_in_current_line + ch_width > cells_in_line && !wcs_state.last_combined) {                 \
            pagerhist_write_bytes(nph, (const uint8_t *)"\r", 1);                                         \
            num_in_current_line = 0;                                                                      \
        }                                                                                                 \
        if (ch_width >= 0 || (int)num_in_current_line >= -ch_width) num_in_current_line += ch_width;      \
        pagerhist_write_bytes(nph, record, count);                                                        \
    }

    while (ringbuf_bytes_used(ph->ringbuf)) {
        ch = pagerhist_remove_char(ph, &count, record);
        if (ch == '\n') {
            initialize_wcs_state(&wcs_state);
            ch_width = 1;
            WRITE_CHAR();
            num_in_current_line = 0;
        } else if (ch != '\r') {
            ch_width = wcswidth_step(&wcs_state, ch);
            WRITE_CHAR();
        }
    }
    // The text is only rewrapped, its last line still adjoins the oldest line of the history
    nph->last_line = ph->last_line;
    nph->last_line_xnum = ph->last_line_xnum;
    ph->last_line = NULL;
    free_pagerhist(self);
    self->pagerhist = nph;
#undef WRITE_CHAR
}

static PyObject *
pagerhist_write(HistoryBuf *self, PyObject *what) {
    if (self->pagerhist && self->pagerhist->maximum_size) {
        if (PyBytes_Check(what)) pagerhist_write_bytes(self->pagerhist, (const uint8_t *)PyBytes_AS_STRING(what), PyBytes_GET_SIZE(what));
        else if (PyUnicode_Check(what) && PyUnicode_READY(what) == 0) {
            Py_UCS4 *buf = PyUnicode_AsUCS4Copy(what);
            if (buf) {
                pagerhist_write_ucs4(self->pagerhist, buf, PyUnicode_GET_LENGTH(what));
                PyMem_Free(buf);
            }
        }
    }
    Py_RETURN_NONE;
}

static const char command_output_start[] = "\x1b]133;C\x1b\\";

static PagerHistoryBuf *
pagerhist_for_export(HistoryBuf *self) {
    PagerHistoryBuf *ph = self->pagerhist;
    if (!ph || !ringbuf_bytes_used(ph->ringbuf)) return NULL;
    pagerhist_ensure_start_is_valid_utf8(ph);
    if (ph->rewrap_needed) pagerhist_rewrap_to(self, self->xnum);
    return self->pagerhist;
}

hyperlink_id_type
historybuf_pagerhist_hyperlink_open(HistoryBuf *self, bool upto_output_start) {
    if (!self->pagerhist || !self->pagerhist->active_hyperlink_id) return 0;
    const PagerHistoryBuf *ph = pagerhist_for_export(self);
    if (!ph) return 0;
    // Continue the link only if the exported part still contains its opening sequence. Searching only that part bounds
    // the scan when the opening has been cut from the pager history, which is when the search finds nothing.
    const size_t sz = ringbuf_bytes_used(ph->ringbuf);
    size_t start = upto_output_start ? ringbuf_find_last(ph->ringbuf, command_output_start, 0) : 0;
    if (start == sz) start = 0; // no output start mark, the whole pager history is exported, see pagerhist_as_bytes()
    return ringbuf_find_last(ph->ringbuf, "\x1b]8;", start) == sz ? 0 : ph->active_hyperlink_id;
}

static PyObject *
pagerhist_bytes(HistoryBuf *self, bool upto_output_start) {
    // a new object that the caller can modify
    const PagerHistoryBuf *ph = pagerhist_for_export(self);
    if (!ph) return PyBytes_FromStringAndSize("", 0);
    const size_t sz = ringbuf_bytes_used(ph->ringbuf);
    PyObject *ans = PyBytes_FromStringAndSize(NULL, sz);
    if (!ans) return NULL;
    char *buf = PyBytes_AS_STRING(ans);
    ringbuf_memcpy_from(buf, ph->ringbuf, sz);
    if (upto_output_start) {
        const size_t start = ringbuf_find_last(ph->ringbuf, command_output_start, 0);
        if (start && start < sz) {
            PyObject *t = PyBytes_FromStringAndSize(buf + start, sz - start);
            Py_DECREF(ans);
            ans = t;
        }
    }
    return ans;
}

static PyObject *
pagerhist_as_bytes(HistoryBuf *self, PyObject *args) {
    int upto_output_start = 0;
    if (!PyArg_ParseTuple(args, "|p", &upto_output_start)) return NULL;
    return pagerhist_bytes(self, upto_output_start);
}

static PyObject *
pagerhist_as_text(HistoryBuf *self, PyObject *args) {
    int upto_output_start = 0, strip_escape_codes = 0, strip_wrap_markers = 0;
    if (!PyArg_ParseTuple(args, "|ppp", &upto_output_start, &strip_escape_codes, &strip_wrap_markers)) return NULL;
    RAII_PyObject(bytes, pagerhist_bytes(self, upto_output_start));
    if (!bytes) return NULL;
    // stripping before decoding avoids creating a str only to discard it
    char *buf = PyBytes_AS_STRING(bytes);
    const size_t sz = strip_kitty_ansi_bytes(buf, PyBytes_GET_SIZE(bytes), strip_escape_codes, strip_wrap_markers);
    return PyUnicode_DecodeUTF8(buf, sz, "ignore");
}

typedef struct {
    Line line;
    HistoryBuf *self;
} GetLineWrapper;

static Line *
get_line(HistoryBuf *self, index_type y, Line *l) {
    init_line(self, index_of(self, self->count - y - 1), l);
    return l;
}

static Line *
get_line_wrapper(void *x, int y) {
    GetLineWrapper *glw = x;
    get_line(glw->self, y, &glw->line);
    return &glw->line;
}

static bool
history_row_cells(void *x, int y, const CPUCell **cells) {
    // y is the index of the line from the oldest, as for get_line_wrapper()
    HistoryBuf *self = ((GetLineWrapper *)x)->self;
    return historybuf_row_cells(self, (int64_t)self->count - 1 - y, cells);
}

static uint8_t
pagerhist_bidi_above(void *x) {
    return historybuf_pagerhist_bidi_open(((GetLineWrapper *)x)->self);
}

static hyperlink_id_type
pagerhist_hyperlink_above(void *x) {
    return historybuf_pagerhist_hyperlink_open(((GetLineWrapper *)x)->self, false);
}

PyObject *
as_text_history_buf(HistoryBuf *self, PyObject *args, ANSIBuf *output) {
    GetLineWrapper glw = {.self = self};
    glw.line.xnum = self->xnum;
    glw.line.text_cache = self->text_cache;
    PyObject *ans = as_text_generic(
        args, &glw, get_line_wrapper, history_row_cells, self->count, output, true, pagerhist_bidi_above, pagerhist_hyperlink_above, NULL, false);
    return ans;
}


static PyObject *
dirty_lines(HistoryBuf *self, PyObject *a UNUSED) {
#define dirty_lines_doc "dirty_lines() -> Line numbers of all lines that have dirty text."
    PyObject *ans = PyList_New(0);
    for (index_type i = 0; i < self->count; i++) {
        if (attrptr(self, i)->has_dirty_text) { PyList_Append(ans, PyLong_FromUnsignedLong(i)); }
    }
    return ans;
}

static PyObject *
pagerhist_rewrap(HistoryBuf *self, PyObject *xnum) {
    if (self->pagerhist) { pagerhist_rewrap_to(self, PyLong_AsUnsignedLong(xnum)); }
    Py_RETURN_NONE;
}

static PyObject *
is_continued(HistoryBuf *self, PyObject *val) {
#define is_continued_doc "is_continued(y) -> Whether the line y is continued or not"
    unsigned long y = PyLong_AsUnsignedLong(val);
    if (y >= self->count) {
        PyErr_SetString(PyExc_ValueError, "Out of bounds.");
        return NULL;
    }
    index_type num = index_of(self, self->count - y - 1);
    if (hb_line_is_continued(self, num)) { Py_RETURN_TRUE; }
    Py_RETURN_FALSE;
}

static PyObject *
endswith_wrap(HistoryBuf *self, PyObject *val UNUSED) {
#define endswith_wrap_doc "endswith_wrap() -> Whether the last line is wrapped at the end of the buffer"
    if (history_buf_endswith_wrap(self)) { Py_RETURN_TRUE; }
    Py_RETURN_FALSE;
}


// Boilerplate {{{
static PyObject *rewrap(HistoryBuf *self, PyObject *args);
#define rewrap_doc ""

static PyMethodDef methods[] = {
    METHOD(line, METH_O) METHOD(is_continued, METH_O) METHOD(endswith_wrap, METH_NOARGS) METHOD(as_ansi, METH_O) METHODB(pagerhist_write, METH_O),
    METHODB(pagerhist_rewrap, METH_O),
    METHODB(pagerhist_as_text, METH_VARARGS),
    METHODB(pagerhist_as_bytes, METH_VARARGS),
    METHOD(dirty_lines, METH_NOARGS) METHOD(push, METH_VARARGS) METHOD(rewrap, METH_VARARGS){NULL, NULL, 0, NULL} /* Sentinel */
};

static PyMemberDef members[] = {
    {"xnum", T_UINT, offsetof(HistoryBuf, xnum), READONLY, "xnum"},
    {"ynum", T_UINT, offsetof(HistoryBuf, ynum), READONLY, "ynum"},
    {"count", T_UINT, offsetof(HistoryBuf, count), READONLY, "count"},
    {NULL} /* Sentinel */
};

PyTypeObject HistoryBuf_Type = {
    PyVarObject_HEAD_INIT(NULL, 0).tp_name = "fast_data_types.HistoryBuf",
    .tp_basicsize = sizeof(HistoryBuf),
    .tp_dealloc = (destructor)dealloc,
    .tp_flags = Py_TPFLAGS_DEFAULT,
    .tp_doc = "History buffers",
    .tp_methods = methods,
    .tp_members = members,
    .tp_str = (reprfunc)__str__,
    .tp_new = new_history_object};

INIT_TYPE(HistoryBuf)

HistoryBuf *
alloc_historybuf(unsigned int lines, unsigned int columns, unsigned int pagerhist_sz, TextCache *tc) {
    return create_historybuf(&HistoryBuf_Type, columns, lines, pagerhist_sz, tc);
}

// }}}

static void
history_buf_set_last_char_as_continuation(HistoryBuf *self, index_type y, bool wrapped) {
    if (self->count > 0) { cpu_lineptr(self, index_of(self, y))[self->xnum - 1].next_char_was_wrapped = wrapped; }
}

index_type
historybuf_next_dest_line(HistoryBuf *self, ANSIBuf *as_ansi_buf, Line *src_line, index_type dest_y, Line *dest_line, bool continued) {
    history_buf_set_last_char_as_continuation(self, 0, continued);
    bool needs_clear;
    index_type idx = historybuf_push(self, as_ansi_buf, &needs_clear);
    *attrptr(self, idx) = src_line->attrs;
    historybuf_note_bidi(self, src_line->attrs);
    init_line(self, idx, dest_line);
    // the slot may hold a stale line from stolen segments
    zero_at_ptr_count(dest_line->cpu_cells, dest_line->xnum);
    return dest_y + 1;
}

HistoryBuf *
historybuf_alloc_for_rewrap(unsigned int columns, HistoryBuf *self) {
    if (!self) return NULL;
    HistoryBuf *ans = alloc_historybuf(self->ynum, columns, 0, self->text_cache);
    if (ans) {
        if (ans->num_segments < self->num_segments) add_segment(ans, self->num_segments - ans->num_segments);
        ans->count = 0;
        ans->start_of_data = 0;
    }
    return ans;
}

void
historybuf_finish_rewrap(HistoryBuf *dest, HistoryBuf *src) {
    for (index_type i = 0; i < dest->count; i++) attrptr(dest, (dest->start_of_data + i) % dest->ynum)->has_dirty_text = true;
    dest->pagerhist = src->pagerhist;
    src->pagerhist = NULL;
    // its readers are renumbered by the caller, see historybuf_live_renumber()
    dest->live = src->live;
    src->live = NULL;
    if (dest->pagerhist) {
        // Its last line no longer adjoins the oldest line of the history when
        // its lines are rewrapped or when lines that did not fit in the
        // history were dropped while rewrapping, without being written to it
        pagerhist_forget_last_line(dest->pagerhist);
        if (dest->xnum != src->xnum && ringbuf_bytes_used(dest->pagerhist->ringbuf)) dest->pagerhist->rewrap_needed = true;
    }
    pagerhist_close_bidi_if_history_empty(dest);
}

void
historybuf_fast_rewrap(HistoryBuf *dest, HistoryBuf *src, index_type count, bool steal) {
    // dest must have been created by historybuf_alloc_for_rewrap() with the same width as src
    dest->count = MIN(count, src->count);
    dest->num_pushed = dest->count;
    dest->start_of_data = src->start_of_data;
    dest->bidi_stamped = src->bidi_stamped;
    dest->line0_cache_valid = false;
    if (steal) {
        SWAP(dest->segments, src->segments);
        SWAP(dest->num_segments, src->num_segments);
        src->count = 0;
        src->start_of_data = 0;
    } else {
        for (index_type i = 0; i < src->num_segments; i++) {
            memcpy(dest->segments[i].cpu_cells, src->segments[i].cpu_cells, SEGMENT_SIZE * src->xnum * sizeof(CPUCell));
            memcpy(dest->segments[i].line_attrs, src->segments[i].line_attrs, SEGMENT_SIZE * sizeof(LineAttrs));
        }
    }
}


static PyObject *
rewrap(HistoryBuf *self, PyObject *args) {
    unsigned xnum;
    if (!PyArg_ParseTuple(args, "I", &xnum)) return NULL;
    ANSIBuf as_ansi_buf = {0};
    LineBuf *dummy = alloc_linebuf(4, self->xnum, self->text_cache);
    if (!dummy) return PyErr_NoMemory();
    RAII_PyObject(cleanup, (PyObject *)dummy);
    (void)cleanup;
    TrackCursor cursors[1] = {{.is_sentinel = true}};
    ResizeResult r = resize_screen_buffers(dummy, self, HISTORY_PRESERVE, 8, xnum, &as_ansi_buf, cursors, NULL);
    free(as_ansi_buf.buf);
    if (!r.ok) return PyErr_NoMemory();
    Py_CLEAR(r.lb);
    return (PyObject *)r.hb;
}
