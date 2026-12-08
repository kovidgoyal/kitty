/*
 * hyperlink.c
 * Copyright (C) 2020 Kovid Goyal <kovid at kovidgoyal.net>
 *
 * Distributed under terms of the GPL3 license.
 */

#include "hyperlink.h"
#include "lineops.h"
#include "charsets.h"
#include <string.h>

#define MAX_KEY_LEN 2048
#define MAX_ID_LEN 256

#define NAME hyperlink_map
#define KEY_TY const char *
#define VAL_TY hyperlink_id_type
#include "kitty-verstable.h"
#define hyperlink_for_loop vt_create_for_loop(hyperlink_map_itr, itr, &pool->map)

typedef const char *hyperlink;
typedef struct HyperLinks {
    hyperlink *items;
    size_t count, capacity;
} HyperLinks;

typedef struct {
    HyperLinks array;
    hyperlink_map map;
    hyperlink_id_type adds_since_last_gc;
} HyperLinkPool;

static void
free_hyperlink_items(HyperLinks array) {
    for (size_t i = 1; i < array.count; i++) free((void *)array.items[i]);
}

static void
clear_pool(HyperLinkPool *pool) {
    if (pool->array.items) {
        free_hyperlink_items(pool->array);
        free(pool->array.items);
    }
    vt_cleanup(&pool->map);
    zero_at_ptr(&(pool->array));
    pool->adds_since_last_gc = 0;
}

HYPERLINK_POOL_HANDLE
alloc_hyperlink_pool(void) {
    HyperLinkPool *ans = calloc(1, sizeof(HyperLinkPool));
    if (ans) vt_init(&ans->map);
    return (HYPERLINK_POOL_HANDLE)ans;
}


void
clear_hyperlink_pool(HYPERLINK_POOL_HANDLE h) {
    if (h) clear_pool((HyperLinkPool *)h);
}


void
free_hyperlink_pool(HYPERLINK_POOL_HANDLE h) {
    if (h) {
        HyperLinkPool *pool = (HyperLinkPool *)h;
        clear_pool(pool);
        free(pool);
    }
}

static const char *
dupstr(const char *src, size_t len) {
    char *ans = malloc(len + 1);
    if (!ans) fatal("Out of memory");
    memcpy(ans, src, len);
    ans[len] = 0;
    return ans;
}

static void
process_cell(HyperLinkPool *pool, hyperlink_id_type *map, HyperLinks clone, CPUCell *c) {
    if (!c->hyperlink_id) return;
    if (c->hyperlink_id >= clone.count) {
        c->hyperlink_id = 0;
        return;
    }
    hyperlink_id_type new_id = map[c->hyperlink_id];
    if (!new_id) {
        new_id = pool->array.count++;
        map[c->hyperlink_id] = new_id;
        pool->array.items[new_id] = clone.items[c->hyperlink_id];
        clone.items[c->hyperlink_id] = NULL;
        if (vt_is_end(vt_insert(&pool->map, pool->array.items[new_id], new_id))) fatal("Out of memory");
    }
    c->hyperlink_id = new_id;
}

static void
process_cells(HyperLinkPool *pool, hyperlink_id_type *map, HyperLinks clone, CPUCell *cells, size_t count) {
    for (size_t i = 0; i < count; i++) process_cell(pool, map, clone, cells + i);
}

static void
process_linebuf(HyperLinkPool *pool, hyperlink_id_type *map, HyperLinks clone, LineBuf *lb) {
    if (lb) process_cells(pool, map, clone, lb->cpu_cell_buf, (size_t)lb->xnum * lb->ynum);
}

static void
remap_hyperlink_ids(Screen *self, bool preserve_hyperlinks_in_history, hyperlink_id_type *map, HyperLinks clone) {
    HyperLinkPool *pool = (HyperLinkPool *)self->hyperlink_pool;
    if (self->historybuf->count && preserve_hyperlinks_in_history) {
        for (index_type y = self->historybuf->count; y-- > 0;)
            process_cells(pool, map, clone, historybuf_cpu_cells(self->historybuf, y), self->historybuf->xnum);
    }
    // The order the cells are visited in gives the new ids, the Go Screen visits them in the same order
    LineBuf *second = self->linebuf, *first = second == self->main_linebuf ? self->alt_linebuf : self->main_linebuf;
    process_cells(pool, map, clone, first->cpu_cell_buf, (size_t)self->lines * self->columns);
    process_cells(pool, map, clone, second->cpu_cell_buf, (size_t)self->lines * self->columns);
    for (unsigned r = 0; r < self->smooth_scroll.count; r++) process_linebuf(pool, map, clone, self->smooth_scroll.regions[r].overflow);
    // The cells shown while rendering is paused and those of the overlay are drawn too, so their ids must follow the
    // renumbering, as in screen_garbage_collect_text_cache()
    process_linebuf(pool, map, clone, self->paused_rendering.linebuf);
    for (unsigned i = 0; i < MAX_SMOOTH_SCROLL_REGIONS; i++) process_linebuf(pool, map, clone, self->paused_rendering.smooth_scroll.copies[i].overflow);
    process_linebuf(pool, map, clone, self->paused_rendering.smooth_scroll.history_row);
    // The overlay buffers have columns cells, overlay_line.xnum is the length of the overlay text, which can be larger
    if (self->overlay_line.cpu_cells) process_cells(pool, map, clone, self->overlay_line.cpu_cells, self->columns);
    if (self->overlay_line.original_line.cpu_cells) process_cells(pool, map, clone, self->overlay_line.original_line.cpu_cells, self->columns);
}

static void
_screen_garbage_collect_hyperlink_pool(Screen *screen, bool preserve_hyperlinks_in_history) {
    HyperLinkPool *pool = (HyperLinkPool *)screen->hyperlink_pool;
    if (!pool->array.count) return;
    pool->adds_since_last_gc = 0;
    RAII_ALLOC(hyperlink_id_type, map, calloc(pool->array.count, sizeof(hyperlink_id_type)));
    RAII_ALLOC(void, buf, malloc(pool->array.count * sizeof(pool->array.items[0])));
    if (!map || !buf) fatal("Out of memory");
    HyperLinks clone = {.capacity = pool->array.count, .count = pool->array.count, .items = buf};
    memcpy(buf, pool->array.items, pool->array.count * sizeof(pool->array.items[0]));
    vt_cleanup(&pool->map);
    pool->array.count = 1; // First id must be 1
    remap_hyperlink_ids(screen, preserve_hyperlinks_in_history, map, clone);
    if (screen->active_hyperlink_id) {
        // The hyperlink the program has open is used by the cells drawn next, so it must follow the renumbering and be kept
        CPUCell active = {.hyperlink_id = screen->active_hyperlink_id};
        process_cell(pool, map, clone, &active);
        screen->active_hyperlink_id = active.hyperlink_id;
    }
    historybuf_remap_pagerhist_hyperlink(screen->historybuf, map, clone.count);
    free_hyperlink_items(clone);
}

void
screen_garbage_collect_hyperlink_pool(Screen *screen) {
    _screen_garbage_collect_hyperlink_pool(screen, true);
}


START_ALLOW_CASE_RANGE
static uint32_t
graphical_char(uint32_t ch) {
    switch (ch) {
        case 0 ... 0x1f: return 0x2400 + ch;
        case 0x7f: return 0x2421;
        case 0x80 ... 0x9f: return 0xfffd; // C1 controls have no control pictures
        default: return ch;
    }
}
END_ALLOW_CASE_RANGE

static size_t
copy_as_valid_utf8(char *dest, size_t dest_sz, const char *src) {
    // Copy src into dest replacing invalid UTF-8 with U+FFFD and control
    // characters with their graphical alternatives, stopping before the first
    // character that would not fit, so that dest is always valid UTF-8 without
    // control characters. Returns the number of bytes written, does not null
    // terminate.
    uint32_t state = UTF8_ACCEPT, prev = UTF8_ACCEPT, codep = 0, ch;
    size_t d = 0;
    char encoded[4];
    for (const char *p = src; *p; p++) {
        switch (decode_utf8(&state, &codep, (uint8_t)*p)) {
            case UTF8_ACCEPT: ch = graphical_char(codep); break;
            case UTF8_REJECT:
                ch = 0xfffd;
                state = UTF8_ACCEPT;
                // re-process the byte that terminated an incomplete sequence
                if (prev != UTF8_ACCEPT) p--;
                break;
            default: prev = state; continue;
        }
        prev = state;
        const unsigned n = encode_utf8(ch, encoded);
        if (d + n > dest_sz) return d;
        memcpy(dest + d, encoded, n);
        d += n;
    }
    if (state != UTF8_ACCEPT && d + 3 <= dest_sz) d += encode_utf8(0xfffd, dest + d);
    return d;
}

hyperlink_id_type
get_id_for_hyperlink(Screen *screen, const char *id, const char *url) {
    if (!url) return 0;
    HyperLinkPool *pool = (HyperLinkPool *)screen->hyperlink_pool;
    static char key[MAX_KEY_LEN] = {0};
    // Keys are stored as valid UTF-8 without control characters as they are
    // passed to Python and written into ANSI escape codes. The key, without
    // its trailing null, is at most MAX_KEY_LEN - 2 bytes.
    const size_t id_len = id ? copy_as_valid_utf8(key, MAX_ID_LEN, id) : 0;
    key[id_len] = ':';
    const size_t url_len = copy_as_valid_utf8(key + id_len + 1, MAX_KEY_LEN - 3 - id_len, url);
    const size_t keylen = id_len + 1 + url_len;
    key[keylen] = 0;
    hyperlink_map_itr itr = vt_get(&pool->map, key);
    if (!vt_is_end(itr)) return itr.data->val;
    // Collect before inserting the new hyperlink, which has no cell references yet.
    if (++pool->adds_since_last_gc > 8192) screen_garbage_collect_hyperlink_pool(screen);
    if (pool->array.count >= HYPERLINK_MAX_NUMBER - 1) {
        screen_garbage_collect_hyperlink_pool(screen);
        if (pool->array.count >= HYPERLINK_MAX_NUMBER - 128) {
            log_error("Too many hyperlinks, discarding hyperlinks in scrollback");
            _screen_garbage_collect_hyperlink_pool(screen, false);
            if (pool->array.count >= HYPERLINK_MAX_NUMBER) {
                log_error("Too many hyperlinks, discarding hyperlink: %s", key);
                return 0;
            }
        }
    }
    if (!pool->array.count) pool->array.count = 1; // First id must be 1
    ensure_space_for(&(pool->array), items, hyperlink, pool->array.count + 1, capacity, 256, false);
    hyperlink_id_type new_id = pool->array.count++;
    pool->array.items[new_id] = dupstr(key, keylen);
    if (vt_is_end(vt_insert(&pool->map, pool->array.items[new_id], new_id))) fatal("Out of memory");
    return new_id;
}

const char *
get_hyperlink_for_id(const HYPERLINK_POOL_HANDLE handle, hyperlink_id_type id, bool only_url) {
    HyperLinkPool *pool = (HyperLinkPool *)handle;
    if (id >= pool->array.count) return NULL;
    return only_url ? strstr(pool->array.items[id], ":") + 1 : pool->array.items[id];
}

PyObject *
screen_hyperlinks_as_set(Screen *screen) {
    HyperLinkPool *pool = (HyperLinkPool *)screen->hyperlink_pool;
    RAII_PyObject(ans, PySet_New(0));
    if (ans) {
        hyperlink_for_loop {
            RAII_PyObject(e, Py_BuildValue("sH", itr.data->key, itr.data->val));
            if (!e || PySet_Add(ans, e) != 0) return NULL;
        }
    }
    Py_XINCREF(ans);
    return ans;
}
