/*
 * lag.h
 * Copyright (C) 2026 Kovid Goyal <kovid at kovidgoyal.net>
 *
 * Distributed under terms of the GPL3 license.
 */

// Detects when frames wait for one another before being shown

#pragma once

#include <stdbool.h>

typedef struct FrameLag {
    double last_shown_at;
    unsigned lagging, on_time, backoff;
} FrameLag;

#define LAGGING_FRAMES_BEFORE_SKIP 4u
#define MAX_LAG_BACKOFF 10u

// Frames are shown one per refresh, in order, so once one waits for another all later frames of continuous output are a
// refresh late. Returns true if the next refresh should be skipped, which ends that without a gap on the screen, as the
// waiting frame is shown in its place. Times are in seconds.
static inline bool
frame_shown(FrameLag *self, double committed_at, double shown_at) {
    if (shown_at <= 0) return false; // it was replaced by a later frame
    const double period = shown_at - self->last_shown_at;
    self->last_shown_at = shown_at;
    // Without waiting for another frame it takes at most three refreshes
    if (shown_at - committed_at < 3 * period + 0.001) {
        self->lagging = 0;
        if (++self->on_time > 120) self->backoff = 0;
        return false;
    }
    self->on_time = 0;
    // Skip less often when it does not help. At first wait for longer than it takes for the skip to have an effect.
    if (++self->lagging < LAGGING_FRAMES_BEFORE_SKIP << self->backoff) return false;
    self->lagging = 0;
    if (self->backoff < MAX_LAG_BACKOFF) self->backoff++;
    return true;
}
