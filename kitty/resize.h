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
    // The number of times the row of dest_y, placed at the top of the screen,
    // moved up again, into the history, and those above it then, so that
    // dest num_pushed + dest_y - scrolled_off is its absolute line number
    index_type scrolled_off;
    // the cursor was one cell past the end of the content of its row and is
    // still there in dest, that is, it is waiting to wrap
    bool pending_wrap;
    bool is_sentinel;
} TrackCursor;

// A position that is followed through a rewrap, such as that of an image
typedef struct TrackedPosition {
    // Relative to the top left of the screen, rows of the history are negative.
    // Replaced by the position after the rewrap.
    int64_t row, column;
    void *owner;
} TrackedPosition;

typedef struct TrackedPositions {
    TrackedPosition *items; // sorted by row and then column
    size_t count;
} TrackedPositions;

typedef struct ResizeResult {
    LineBuf *lb;
    HistoryBuf *hb;
    bool ok;
    index_type num_content_lines_before, num_content_lines_after;
    // The lines of hb, with absolute line numbers before this, are the lines
    // of the history that was resized, the newer ones are from the screen,
    // see historybuf_live_renumber()
    uint64_t hb_num_pushed_from_history;
    // The cells before this of the newest of those lines are from the history,
    // the rest from the screen, zero when all of it is from the history
    index_type hb_history_x;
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

ResizeResult resize_screen_buffers(
    LineBuf *lb,
    HistoryBuf *hb,
    HistoryResizeMode hb_mode,
    index_type lines,
    index_type columns,
    ANSIBuf *as_ansi_buf,
    TrackCursor *cursors,
    const TrackedPositions *positions);
ResizeResult resize_screen_buffer_without_rewrap(LineBuf *lb, index_type lines, index_type columns, TrackCursor *cursors);
