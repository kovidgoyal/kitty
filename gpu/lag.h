/*
 * lag.h
 * Copyright (C) 2026 Kovid Goyal <kovid at kovidgoyal.net>
 *
 * Distributed under terms of the GPL3 license.
 */

// Detects when frames wait for one another before being shown

#pragma once

#include <math.h>
#include <stdbool.h>

typedef struct FrameLag {
    double last_shown_at;
    // The number of refreshes frames take to be shown when they do not wait for one another, zero if not known
    unsigned normal_refreshes;
    unsigned lagging, on_time, faster, backoff, failed_skips;
} FrameLag;

// Depends on the refresh rate and how long the GPU takes, typically two at 60Hz and three at 120Hz
#define MIN_NORMAL_REFRESHES 2u
// Frames are not drawn exactly at the start of a refresh
#define REFRESHES_TOLERANCE 0.4
#define LAGGING_FRAMES_BEFORE_SKIP 4u
#define MAX_LAG_BACKOFF 10u
// If this many skips in a row do not help, frames are not waiting for one another, they just take that long
#define MAX_FAILED_SKIPS 3u
// Frames in a row that are on time or faster than normal before past failures are forgotten
#define FRAMES_TO_SETTLE 120u
// How often to check if frames that take longer than usual to be shown have started waiting for one another
#define FRAMES_BETWEEN_CHECKS 2048u

// Frames are shown one per refresh, in order, so once one waits for another all later frames of continuous output are a
// refresh late. Returns true if the next refresh should be skipped, which ends that without a gap on the screen, as the
// waiting frame is shown in its place. Times are in seconds.
static inline bool
frame_shown(FrameLag *self, double committed_at, double shown_at) {
    if (shown_at <= 0) return false; // it was replaced by a later frame
    const double period = shown_at - self->last_shown_at;
    self->last_shown_at = shown_at;
    if (period <= 0) return false;
    if (!self->normal_refreshes) self->normal_refreshes = MIN_NORMAL_REFRESHES;
    // After a pause the period is large, making this small, which is correct as there is no frame to wait for
    const double refreshes = (shown_at - committed_at) / period - REFRESHES_TOLERANCE;
    if (refreshes <= self->normal_refreshes) {
        self->lagging = 0;
        if (++self->on_time >= LAGGING_FRAMES_BEFORE_SKIP) self->failed_skips = 0;
        if (self->on_time > FRAMES_TO_SETTLE) self->backoff = 0;
        // The GPU might have become less busy
        if (self->normal_refreshes > MIN_NORMAL_REFRESHES && refreshes <= self->normal_refreshes - 1) {
            if (++self->faster > FRAMES_TO_SETTLE) {
                self->normal_refreshes--;
                self->faster = 0;
            }
        } else self->faster = 0;
        return self->normal_refreshes > MIN_NORMAL_REFRESHES && !self->faster && self->on_time % FRAMES_BETWEEN_CHECKS == 0;
    }
    self->on_time = 0;
    self->faster = 0;
    // Skip less often when it does not help. At first wait for longer than it takes for the skip to have an effect.
    if (++self->lagging < LAGGING_FRAMES_BEFORE_SKIP << self->backoff) return false;
    self->lagging = 0;
    if (self->failed_skips >= MAX_FAILED_SKIPS) {
        self->normal_refreshes = (unsigned)ceil(refreshes);
        self->failed_skips = self->backoff = 0;
        return false;
    }
    self->failed_skips++;
    if (self->backoff < MAX_LAG_BACKOFF) self->backoff++;
    return true;
}
