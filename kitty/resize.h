/*
 * resize.h
 * Copyright (C) 2024 Kovid Goyal <kovid at kovidgoyal.net>
 *
 * Distributed under terms of the GPL3 license.
 */

#pragma once
#include "line-buf.h"
#include "history.h"

typedef struct TrackCursor {
    index_type x, y;
    index_type dest_x, dest_y;
    // dest_x, dest_y have been set by the rewrap, so dest_y moves with the rows above it
    bool placed;
    // the cursor was one cell past the end of the content of its row and is
    // still there in dest, that is, it is waiting to wrap
    bool pending_wrap;
    bool is_sentinel;
} TrackCursor;

typedef struct ResizeResult {
    LineBuf *lb;
    HistoryBuf *hb;
    bool ok;
    index_type num_content_lines_before, num_content_lines_after;
} ResizeResult;

typedef enum HistoryResizeMode {
    // hb is never modified
    HISTORY_PRESERVE,
    // on success the storage of hb may be moved into the result, leaving hb
    // empty, so hb must be discarded. On failure hb is left untouched.
    HISTORY_CONSUME,
    // as HISTORY_CONSUME but never reuse unchanged lines, used in tests
    HISTORY_CONSUME_NO_REUSE,
} HistoryResizeMode;

ResizeResult
resize_screen_buffers(LineBuf *lb, HistoryBuf *hb, HistoryResizeMode hb_mode, index_type lines, index_type columns, ANSIBuf *as_ansi_buf, TrackCursor *cursors);
ResizeResult resize_screen_buffer_without_rewrap(LineBuf *lb, index_type lines, index_type columns, TrackCursor *cursors);
