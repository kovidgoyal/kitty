/*
 * line-buf.h
 * Copyright (C) 2024 Kovid Goyal <kovid at kovidgoyal.net>
 *
 * Distributed under terms of the GPL3 license.
 */

#pragma once

#include "line.h"
#include "text-cache.h"

typedef struct {
    PyObject_HEAD

        RenderCell *render_cell_buf;
    CPUCell *cpu_cell_buf;
    index_type xnum, ynum, *line_map, *scratch;
    LineAttrs *line_attrs;
    int64_t *line_times;
    Line *line;
    TextCache *text_cache;
    bool bidi_stamped;       // set by the first bidi record written into this buffer, cleared by RIS or when no record is left
    bool bidi_maybe_unstamp; // a line may have become empty since the last look for a record, see bidi_prepare_live
} LineBuf;


LineBuf *alloc_linebuf(unsigned int, unsigned int, TextCache *);
bool linebuf_record_line_times(LineBuf *self);

static inline int64_t
linebuf_line_time(const LineBuf *self, index_type y) {
    return self->line_times ? self->line_times[self->line_map[y]] : 0;
}

static inline void
linebuf_set_line_time(LineBuf *self, index_type y, int64_t line_time) {
    if (self->line_times) self->line_times[self->line_map[y]] = line_time;
}
