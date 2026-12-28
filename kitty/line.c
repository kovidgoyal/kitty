/*
 * line.c
 * Copyright (C) 2016 Kovid Goyal <kovid at kovidgoyal.net>
 *
 * Distributed under terms of the GPL3 license.
 */


#include "state.h"
#include "unicode-data.h"
#include "lineops.h"
#include "charsets.h"
#include "control-codes.h"

extern PyTypeObject Cursor_Type;
static_assert(sizeof(char_type) == sizeof(Py_UCS4), "Need to perform conversion to Py_UCS4");

static void
dealloc(Line *self) {
    if (self->needs_free) {
        PyMem_Free(self->cpu_cells);
        PyMem_Free(self->render_cells);
    }
    tc_decref(self->text_cache);
    Py_TYPE(self)->tp_free((PyObject *)self);
}

static unsigned
nonnegative_integer_as_utf32(unsigned num, ANSIBuf *output) {
    unsigned num_digits = 0;
    if (!num) num_digits = 1;
    else {
        unsigned temp = num;
        while (temp > 0) {
            temp /= 10;
            num_digits++;
        }
    }
    ensure_space_for(output, buf, output->buf[0], output->len + num_digits, capacity, 2048, false);
    if (!num) output->buf[output->len++] = '0';
    else {
        char_type *result = output->buf + output->len;
        unsigned i = num_digits - 1;
        do {
            uint32_t digit = num % 10;
            result[i--] = '0' + digit;
            num /= 10;
            output->len++;
        } while (num > 0);
    }
    return num_digits;
}

static void
ensure_space_in_ansi_output_buf(ANSILineState *s, size_t extra) {
    ensure_space_for(s->output_buf, buf, s->output_buf->buf[0], s->output_buf->len + extra, capacity, 2048, false);
}

typedef struct MulticellAnsiPart {
    index_type columns, rows;
} MulticellAnsiPart;

static unsigned
write_multicell_ansi_prefix(ANSILineState *s, const CPUCell *mcd, const MulticellAnsiPart *part) {
    // When part is not NULL, the escape code draws the part of the char
    // that is part->columns by part->rows cells from the cell mcd
    ensure_space_in_ansi_output_buf(s, 128);
    s->current_multicell_state = mcd;
    s->escape_code_written = true;
    unsigned pos = s->output_buf->len;
#define w(x) s->output_buf->buf[s->output_buf->len++] = x
    w(0x1b);
    w(']');
    for (unsigned i = 0; i < sizeof(xstr(TEXT_SIZE_CODE)) - 1; i++) w(xstr(TEXT_SIZE_CODE)[i]);
    w(';');
    if (!mcd->natural_width || part) {
        w('w');
        w('=');
        nonnegative_integer_as_utf32(mcd->width, s->output_buf);
        w(':');
    }
    if (mcd->scale > 1) {
        w('s');
        w('=');
        nonnegative_integer_as_utf32(mcd->scale, s->output_buf);
        w(':');
    }
    if (mcd->subscale_n) {
        w('n');
        w('=');
        nonnegative_integer_as_utf32(mcd->subscale_n, s->output_buf);
        w(':');
    }
    if (mcd->subscale_d) {
        w('d');
        w('=');
        nonnegative_integer_as_utf32(mcd->subscale_d, s->output_buf);
        w(':');
    }
    if (mcd->valign) {
        w('v');
        w('=');
        nonnegative_integer_as_utf32(mcd->valign, s->output_buf);
        w(':');
    }
    if (mcd->halign) {
        w('h');
        w('=');
        nonnegative_integer_as_utf32(mcd->halign, s->output_buf);
        w(':');
    }
    if (part) {
        if (mcd->x) {
            w('x');
            w('=');
            nonnegative_integer_as_utf32(mcd->x, s->output_buf);
            w(':');
        }
        if (mcd->y) {
            w('y');
            w('=');
            nonnegative_integer_as_utf32(mcd->y, s->output_buf);
            w(':');
        }
        if (part->columns != (index_type)mcd_x_limit(mcd) - mcd->x) {
            w('c');
            w('=');
            nonnegative_integer_as_utf32(part->columns, s->output_buf);
            w(':');
        }
        if (part->rows != (index_type)mcd->scale - mcd->y) {
            w('r');
            w('=');
            nonnegative_integer_as_utf32(part->rows, s->output_buf);
            w(':');
        }
    }
    if (s->output_buf->buf[s->output_buf->len - 1] == ':') s->output_buf->len--;
    w(';');
#undef w
    return s->output_buf->len - pos;
}

static void
close_multicell(ANSILineState *s) {
    if (s->current_multicell_state) {
        ensure_space_in_ansi_output_buf(s, 1);
        s->output_buf->buf[s->output_buf->len++] = '\a';
        s->current_multicell_state = NULL;
    }
}

static void
start_multicell_if_needed(ANSILineState *s, const CPUCell *c) {
    if (!c->natural_width || c->scale > 1 || c->subscale_n || c->subscale_d || c->valign || c->halign) write_multicell_ansi_prefix(s, c, NULL);
}

static bool
multicell_is_continuation_of_previous(const CPUCell *prev, const CPUCell *curr) {
    if (prev->scale != curr->scale || prev->subscale_n != curr->subscale_n || prev->subscale_d != curr->subscale_d || prev->valign != curr->valign ||
        prev->halign != curr->halign)
        return false;
    // All the text of an escape code with a non-zero width is drawn in a single block, so only chars of natural width, whose
    // text is split into cells, can be written in the same escape code
    return prev->natural_width && curr->natural_width;
}

static index_type
rows_continuing_multicell_char(ANSILineState *s, const Line *line, MulticellColumns cols, int step, index_type max) {
    // The number of rows, up to max, next to the line being written, below it
    // when step is 1 and above it when step is -1, that continue the
    // multicell char whose cells in the line are in the columns cols. Rows
    // that are not known are assumed to continue it.
    const CPUCell *ref = line->cpu_cells + cols.start;
    for (index_type n = 0; n < max; n++) {
        const int dy = step * (int)(n + 1);
        const CPUCell *other;
        if (!s->neighbour_row || !s->neighbour_row(s->neighbour_row_ctx, dy, &other)) return max;
        if (!other || !continues_multicell_char(other + cols.start, ref, (index_type)((int)ref->y + dy))) return n;
        const MulticellColumns ocols = multicell_char_columns(other, line->xnum, cols.start);
        if (ocols.start != cols.start || ocols.limit != cols.limit) return n;
    }
    return max;
}

static index_type
text_in_cell_ansi(ANSILineState *s, const Line *line, index_type x, bool skip_multiline_non_zero_lines) {
    // A multicell char is written at its first cell. When
    // skip_multiline_non_zero_lines is true, chars continuing from the row
    // above are not written, as they are written with it. A complete char,
    // whose top row is the line, is written as such, with its rows below the
    // line, as a terminal skips the cells of the rows after the first of a
    // multiline char when writing the lines below. Otherwise the part of the
    // char present, from the line down, is written, see the "Drawing part of
    // a character" section of docs/text-sizing-protocol.rst.
    const CPUCell *c = line->cpu_cells + x;
    TextCache *tc = line->text_cache;
    index_type num_cells_to_skip_for_tab = 0;
    bool is_part = false;
    if (c->is_multicell) {
        const MulticellColumns cols = multicell_char_columns(line->cpu_cells, line->xnum, x);
        if (x != cols.start) return num_cells_to_skip_for_tab;
        if (skip_multiline_non_zero_lines && c->y && rows_continuing_multicell_char(s, line, cols, -1, 1)) {
            if (!s->skipped_limit || s->skipped_limit != cols.start) s->skipped_start = cols.start;
            s->skipped_limit = cols.limit;
            return num_cells_to_skip_for_tab;
        }
        const index_type below = c->scale > c->y + 1u ? c->scale - c->y - 1u : 0;
        const index_type down = below ? rows_continuing_multicell_char(s, line, cols, 1, below) : 0;
        if (!c->y && down == below && multicell_char_columns_are_complete(line->cpu_cells, cols)) {
            if (s->current_multicell_state) {
                if (!multicell_is_continuation_of_previous(s->current_multicell_state, c)) {
                    close_multicell(s);
                    start_multicell_if_needed(s, c);
                }
            } else start_multicell_if_needed(s, c);
        } else {
            close_multicell(s);
            if (s->skipped_limit ? s->skipped_limit == x : (s->skipped_before_line && x == 0)) {
                // A terminal moves the cursor past the cells not written when
                // writing text over them, but parts are drawn exactly at the
                // cursor. So write a space, which is moved past them, and move
                // back over it, rather than moving the cursor forward, which
                // would not wrap when the cells are at the start of a line
                // that continues the line above.
                ensure_space_in_ansi_output_buf(s, 4);
                s->output_buf->buf[s->output_buf->len++] = ' ';
                s->output_buf->buf[s->output_buf->len++] = 0x1b;
                s->output_buf->buf[s->output_buf->len++] = '[';
                s->output_buf->buf[s->output_buf->len++] = 'D';
                s->escape_code_written = true;
            }
            const MulticellAnsiPart part = {.columns = cols.limit - cols.start, .rows = down + 1};
            write_multicell_ansi_prefix(s, c, &part);
            is_part = true;
        }
    } else close_multicell(s);
    s->skipped_limit = 0;
    s->skipped_before_line = false;

    s->wrote_text = true;
    size_t pos = s->output_buf->len;
    if (c->ch_is_idx) {
        tc_chars_at_index_ansi(tc, c->ch_or_idx, s->output_buf);
    } else {
        ensure_space_in_ansi_output_buf(s, 2);
        s->output_buf->buf[s->output_buf->len++] = c->ch_or_idx;
    }
    if (s->output_buf->len > pos) {
        switch (s->output_buf->buf[pos]) {
            case 0: s->output_buf->buf[pos] = ' '; break;
            case '\t': {
                index_type n = s->output_buf->len - pos;
                if (n > 1) {
                    num_cells_to_skip_for_tab = s->output_buf->buf[s->output_buf->len - n + 1];
                    s->output_buf->len -= n - 1;
                    // An image starts in the cells the tab moves the cursor over, so they are written as spaces, as
                    // images are placed at the cursor, see write_placements_before()
                    if (UNLIKELY(s->num_placements) && s->placements->column <= x + num_cells_to_skip_for_tab) {
                        s->output_buf->buf[pos] = ' ';
                        num_cells_to_skip_for_tab = 0;
                    }
                }
            } break;
        }
    }
    // A part is never continued by the next char, as it is drawn in a block of cells of its own
    if (is_part) close_multicell(s);
    return num_cells_to_skip_for_tab;
}


unsigned int
line_length(Line *self) {
    index_type last = self->xnum - 1;
    for (index_type i = 0; i < self->xnum; i++) {
        if (!cell_is_char(self->cpu_cells + last - i, BLANK_CHAR)) return self->xnum - i;
    }
    return 0;
}

// URL detection {{{

static bool
is_hostname_char(char_type ch) {
    return ch == '[' || ch == ']' || is_url_char(ch);
}

static bool
is_hostname_lc(const ListOfChars *lc) {
    for (size_t i = 0; i < lc->count; i++)
        if (!is_hostname_char(lc->chars[i])) return false;
    return true;
}

static bool
is_url_lc(const ListOfChars *lc) {
    for (size_t i = 0; i < lc->count; i++)
        if (!is_url_char(lc->chars[i])) return false;
    return true;
}

// The extent of chars is found from the cells that actually continue them, as
// a multicell char can be split by a horizontally scrolled smooth scroll
// region, so that the x of a cell does not give the position of the first cell
// of its char, and every step moves by at least one cell.

index_type
next_char_pos(const Line *self, index_type x, index_type num) {
    while (num-- && x < self->xnum) x = multicell_char_columns(self->cpu_cells, self->xnum, x).limit;
    return x;
}

index_type
prev_char_pos(const Line *self, index_type x, index_type num) {
    if (x >= self->xnum) return self->xnum;
    x = multicell_char_columns(self->cpu_cells, self->xnum, x).start;
    while (num--) {
        if (!x) return self->xnum;
        x = multicell_char_columns(self->cpu_cells, self->xnum, x - 1).start;
    }
    return x;
}


static index_type
find_colon_slash(Line *self, index_type x, index_type limit, ListOfChars *lc, index_type scale) {
    // Find :// at or before x
    index_type pos = MIN(x, self->xnum - 1);
    enum URL_PARSER_STATES { ANY, FIRST_SLASH, SECOND_SLASH };
    enum URL_PARSER_STATES state = ANY;
    limit = MAX(2u, limit);
    if (pos < limit) return 0;
    const CPUCell *c = self->cpu_cells + pos;
    index_type n;
#define next_char_is(num, ch) \
    ((n = next_char_pos(self, pos, num)) < self->xnum && cell_is_char(self->cpu_cells + n, ch) && cell_scale(self->cpu_cells + n) == scale)
    if (cell_is_char(c, ':')) {
        if (next_char_is(1, '/') && next_char_is(2, '/')) state = SECOND_SLASH;
    } else if (cell_is_char(c, '/')) {
        if (next_char_is(1, '/')) state = FIRST_SLASH;
    }
#undef next_char_is

    do {
        text_in_cell(c, self->text_cache, lc);
        if (!is_hostname_lc(lc)) return false;
        switch (state) {
            case ANY:
                if (cell_is_char(c, '/')) state = FIRST_SLASH;
                break;
            case FIRST_SLASH: state = cell_is_char(c, '/') ? SECOND_SLASH : ANY; break;
            case SECOND_SLASH:
                if (cell_is_char(c, ':')) return pos;
                state = cell_is_char(c, '/') ? SECOND_SLASH : ANY;
                break;
        }
        pos = prev_char_pos(self, pos, 1);
        if (pos >= self->xnum) break;
        c = self->cpu_cells + pos;
        if (cell_scale(c) != scale) break;
    } while (pos >= limit);
    return 0;
}

static bool
prefix_matches(Line *self, index_type at, const char_type *prefix, index_type prefix_len, index_type scale) {
    if (prefix_len > at) return false;
    while (prefix_len--) {
        at = prev_char_pos(self, at, 1);
        if (at >= self->xnum || cell_scale(self->cpu_cells + at) != scale || !cell_is_char(self->cpu_cells + at, prefix[prefix_len])) return false;
    }
    return true;
}

static bool
has_url_prefix_at(Line *self, const index_type at, index_type *ans, index_type scale) {
    for (size_t i = 0; i < OPT(url_prefixes.num); i++) {
        index_type prefix_len = OPT(url_prefixes.values[i].len);
        if (at < prefix_len) continue;
        if (prefix_matches(self, at, OPT(url_prefixes.values[i].string), prefix_len, scale)) {
            *ans = prev_char_pos(self, at, prefix_len);
            if (*ans < self->xnum) return true;
        }
    }
    return false;
}

static index_type
end_of_hostname_chars(Line *self, const index_type x, const index_type limit, ListOfChars *lc, const index_type scale) {
    // The position of the last char of the run of hostname chars from x that
    // starts at or before limit, x if there is no such char after x
    index_type pos = x, n;
    while ((n = next_char_pos(self, pos, 1)) < self->xnum && n <= limit) {
        const CPUCell *c = self->cpu_cells + n;
        if (cell_scale(c) != scale) break;
        text_in_cell(c, self->text_cache, lc);
        if (!is_hostname_lc(lc)) break;
        pos = n;
    }
    return pos;
}

#define MIN_URL_LEN 5

static bool
has_url_beyond_colon_slash(Line *self, const index_type x, ListOfChars *lc, const index_type scale) {
    unsigned num_of_slashes = 0;
    index_type pos = x, num_chars = 0;
    while ((pos = next_char_pos(self, pos, 1)) < self->xnum && num_chars++ < MIN_URL_LEN + 2) {
        const CPUCell *c = self->cpu_cells + pos;
        if (cell_scale(c) != scale) return false;
        text_in_cell(c, self->text_cache, lc);
        if (num_of_slashes < 3) {
            if (!is_hostname_lc(lc)) return false;
            if (lc->count == 1 && lc->chars[0] == '/') num_of_slashes++;
        } else {
            for (size_t n = 0; n < lc->count; n++)
                if (!is_url_char(lc->chars[n])) return false;
        }
    }
    return true;
}

index_type
line_url_start_at(Line *self, index_type x, ListOfChars *lc) {
    // Find the starting cell for a URL that contains the position x. A URL is defined as
    // known-prefix://url-chars. If no URL is found self->xnum is returned.
    if (x >= self->xnum || self->xnum <= MIN_URL_LEN + 3) return self->xnum;
    x = multicell_char_columns(self->cpu_cells, self->xnum, x).start;
    index_type ds_pos = 0, t, scale = cell_scale(self->cpu_cells + x);
    // First look for :// ahead of x, in the hostname chars following x, so that
    // a char after the URL, such as a trailing space, does not prevent finding it
    const index_type ahead = end_of_hostname_chars(self, x, x + OPT(url_prefixes).max_prefix_len + 3, lc, scale);
    ds_pos = find_colon_slash(self, ahead, x < 2 ? 0 : x - 2, lc, scale);
    if (ds_pos != 0 && has_url_beyond_colon_slash(self, ds_pos, lc, scale)) {
        if (has_url_prefix_at(self, ds_pos, &t, scale) && t <= x) return t;
    }
    ds_pos = find_colon_slash(self, x, 0, lc, scale);
    if (ds_pos == 0 || self->xnum < ds_pos + MIN_URL_LEN + 3 || !has_url_beyond_colon_slash(self, ds_pos, lc, scale)) return self->xnum;
    if (has_url_prefix_at(self, ds_pos, &t, scale)) return t;
    return self->xnum;
}

static bool
is_pos_ok_for_url(Line *self, index_type x, bool in_hostname, index_type last_hostname_char_pos, ListOfChars *lc) {
    if (x >= self->xnum) return false;
    text_in_cell(self->cpu_cells + x, self->text_cache, lc);
    if (in_hostname && x <= last_hostname_char_pos) return is_hostname_lc(lc);
    return is_url_lc(lc);
}

static char_type
url_sentinel_opener(char_type sentinel) {
    switch (sentinel) {
        case ')': return '(';
        case ']': return '[';
        case '}': return '{';
        case '>': return '<';
        default: return 0;
    }
}

// Whether the cell at n ends a URL that is enclosed in brackets. A closing bracket
// ends it only when it balances the bracket before the URL, so that URLs that
// contain brackets themselves, such as (https://en.wikipedia.org/wiki/Foo_(bar)),
// are not cut short. bracket_depth counts the brackets opened inside the URL and
// is updated for the cell, so this must be called exactly once per cell, in order.
static bool
is_url_sentinel(Line *self, index_type n, char_type sentinel, unsigned *bracket_depth) {
    if (!sentinel) return false;
    const char_type opener = url_sentinel_opener(sentinel);
    if (opener && cell_is_char(self->cpu_cells + n, opener)) {
        (*bracket_depth)++;
        return false;
    }
    if (!cell_is_char(self->cpu_cells + n, sentinel)) return false;
    if (opener && *bracket_depth) {
        (*bracket_depth)--;
        return false;
    }
    return true;
}

bool
url_bracket_depth(Line *self, index_type start, index_type end, char_type sentinel, unsigned *bracket_depth) {
    // Set bracket_depth to the number of brackets opened and not yet closed in
    // the cells [start, end) of a URL. Returns false if the URL ends before end,
    // at a sentinel that is not part of it.
    *bracket_depth = 0;
    if (!sentinel) return true;
    for (index_type n = start; n < end && n < self->xnum; n = next_char_pos(self, n, 1)) {
        if (is_url_sentinel(self, n, sentinel, bracket_depth)) return false;
    }
    return true;
}

index_type
line_url_end_at(
    Line *self,
    index_type x,
    bool check_short,
    char_type sentinel,
    unsigned *bracket_depth,
    bool next_line_starts_with_url_chars,
    bool in_hostname,
    index_type last_hostname_char_pos,
    ListOfChars *lc) {
    index_type ans = x;
    unsigned depth = bracket_depth ? *bracket_depth : 0;
#define is_not_ok(n) (is_url_sentinel(self, n, sentinel, &depth) || !is_pos_ok_for_url(self, n, in_hostname, last_hostname_char_pos, lc))
    if (x >= self->xnum || (check_short && self->xnum <= MIN_URL_LEN + 3) || is_not_ok(x)) return 0;
    index_type n = ans;
    while ((n = next_char_pos(self, ans, 1)) < self->xnum) {
        if (is_not_ok(n)) break;
        ans = n;
    }
#undef is_not_ok
    if (next_char_pos(self, ans, 1) < self->xnum || !next_line_starts_with_url_chars) {
        while (ans > x && !self->cpu_cells[ans].ch_is_idx && can_strip_from_end_of_url(self->cpu_cells[ans].ch_or_idx)) {
            n = prev_char_pos(self, ans, 1);
            if (n >= self->xnum || n < x) break;
            ans = n;
        }
    }
    if (bracket_depth) *bracket_depth = depth;
    return ans;
}

bool
line_startswith_url_chars(Line *self, bool in_hostname, ListOfChars *lc) {
    text_in_cell(self->cpu_cells, self->text_cache, lc);
    if (in_hostname) return is_hostname_lc(lc);
    return is_url_lc(lc);
}

index_type
find_char(Line *self, index_type start, char_type ch) {
    do {
        if (cell_is_char(self->cpu_cells + start, ch)) return start;
    } while ((start = next_char_pos(self, start, 1)) < self->xnum);
    return self->xnum;
}

char_type
get_url_sentinel(Line *line, index_type url_start) {
    char_type before = 0, sentinel;
    if (url_start > 0 && url_start < line->xnum) {
        index_type n = prev_char_pos(line, url_start, 1);
        if (n < line->xnum) before = cell_first_char(line->cpu_cells + n, line->text_cache);
    }
    switch (before) {
        case '"':
        case '\'':
        case '*': sentinel = before; break;
        case '(': sentinel = ')'; break;
        case '[': sentinel = ']'; break;
        case '{': sentinel = '}'; break;
        case '<': sentinel = '>'; break;
        default: sentinel = 0; break;
    }
    return sentinel;
}


static PyObject *
url_start_at(Line *self, PyObject *x) {
#define url_start_at_doc "url_start_at(x) -> Return the start cell number for a URL containing x or self->xnum if not found"
    RAII_ListOfChars(lc);
    return PyLong_FromUnsignedLong((unsigned long)line_url_start_at(self, PyLong_AsUnsignedLong(x), &lc));
}

static PyObject *
url_end_at(Line *self, PyObject *args) {
#define url_end_at_doc "url_end_at(x) -> Return the end cell number for a URL containing x or 0 if not found"
    unsigned int x, sentinel = 0;
    int next_line_starts_with_url_chars = 0;
    if (!PyArg_ParseTuple(args, "I|Ip", &x, &sentinel, &next_line_starts_with_url_chars)) return NULL;
    RAII_ListOfChars(lc);
    return PyLong_FromUnsignedLong((unsigned long)line_url_end_at(self, x, true, sentinel, NULL, next_line_starts_with_url_chars, false, self->xnum, &lc));
}

// }}}

static PyObject *
text_at(Line *self, Py_ssize_t xval) {
#define text_at_doc "[x] -> Return the text in the specified cell"
    if ((unsigned)xval >= self->xnum) {
        PyErr_SetString(PyExc_IndexError, "Column number out of bounds");
        return NULL;
    }
    const CPUCell *cell = self->cpu_cells + xval;
    if (cell->ch_is_idx) {
        RAII_ListOfChars(lc);
        tc_chars_at_index(self->text_cache, cell->ch_or_idx, &lc);
        if (cell->is_multicell) {
            if (cell->x || cell->y || !lc.count) return PyUnicode_FromKindAndData(PyUnicode_4BYTE_KIND, lc.chars, 0);
            return PyUnicode_FromKindAndData(PyUnicode_4BYTE_KIND, lc.chars + 1, lc.count - 1);
        }
        return PyUnicode_FromKindAndData(PyUnicode_4BYTE_KIND, lc.chars, lc.count);
    }
    Py_UCS4 ch = cell->ch_or_idx;
    return PyUnicode_FromKindAndData(PyUnicode_4BYTE_KIND, &ch, 1);
}

size_t
cell_as_unicode_for_fallback(const ListOfChars *lc, Py_UCS4 *buf, size_t sz) {
    size_t n = 1;
    buf[0] = lc->chars[0] ? lc->chars[0] : ' ';
    if (buf[0] != '\t') {
        for (unsigned i = 1; i < lc->count && n < sz; i++) {
            if (lc->chars[i] != VS15 && lc->chars[i] != VS16) buf[n++] = lc->chars[i];
        }
    } else buf[0] = ' ';
    return n;
}

size_t
cell_as_utf8_for_fallback(const ListOfChars *lc, char *buf, size_t sz) {
    char_type ch = lc->chars[0] ? lc->chars[0] : ' ';
    bool include_cc = true;
    if (ch == '\t') {
        ch = ' ';
        include_cc = false;
    }
    size_t n = encode_utf8(ch, buf);
    if (include_cc) {
        for (unsigned i = 1; i < lc->count && sz > n + 4; i++) {
            char_type ch = lc->chars[i];
            if (ch != VS15 && ch != VS16) n += encode_utf8(ch, buf + n);
        }
    }
    buf[n] = 0;
    return n;
}

index_type
cells_of_tab_from_lines_above(const Line *self, neighbour_row_func *neighbour_row, void *neighbour_row_ctx, int *dy, index_type *tab_x) {
    // The number of cells at the start of the line covered by a tab, at tab_x in the row dy below, that a resize wrapped.
    // Wider tabs are not looked for, as doing that for every row of a long line of spaces takes quadratic time
    enum { MAX_TAB_CELLS = 512 };
    if (!cell_is_tab_filler(self->cpu_cells)) return 0;
    index_type num_spaces = 0;
    const CPUCell *above;
    for (*dy = -1; num_spaces < MAX_TAB_CELLS && neighbour_row(neighbour_row_ctx, *dy, &above) && above && above[self->xnum - 1].next_char_was_wrapped;
         (*dy)--) {
        index_type x = self->xnum;
        while (x && cell_is_tab_filler(above + x - 1)) x--;
        num_spaces += self->xnum - x;
        if (!x) continue;
        const CPUCell *c = above + x - 1;
        if (!c->ch_is_idx || c->is_multicell) return 0;
        RAII_ListOfChars(lc);
        text_in_cell(c, self->text_cache, &lc);
        if (lc.count < 2 || lc.chars[0] != '\t' || lc.chars[1] <= num_spaces) return 0;
        *tab_x = x - 1;
        const index_type limit = MIN(self->xnum, lc.chars[1] - num_spaces);
        for (x = 1; x < limit && cell_is_tab_filler(self->cpu_cells + x); x++);
        return x;
    }
    return 0;
}

bool
unicode_in_range(
    const Line *self,
    const index_type start,
    const index_type limit,
    const bool include_cc,
    const bool add_trailing_newline,
    const bool skip_zero_cells,
    bool skip_multiline_non_zero_lines,
    bool (*neighbour_row)(void *ctx, int dy, const CPUCell **cells),
    void *neighbour_row_ctx,
    ANSIBuf *buf) {
    // The text of a multicell char is in the first of its cells in the line,
    // and, when skip_multiline_non_zero_lines is true, only in the top row of
    // the part of it present, see text_in_cell_ansi()
    static const size_t initial_cap = 4096;
    ListOfChars lc;
    if (!buf->buf) {
        buf->buf = malloc(initial_cap * sizeof(buf->buf[0]));
        if (!buf->buf) return false;
        buf->capacity = initial_cap;
    }
    for (index_type i = start; i < limit; i++) {
        lc.chars = buf->buf + buf->len;
        lc.capacity = buf->capacity - buf->len;
        while (!text_in_cell_without_alloc(self->cpu_cells + i, self->text_cache, &lc)) {
            size_t ns = MAX(initial_cap, 2 * buf->capacity);
            char_type *np = realloc(buf->buf, ns * sizeof(buf->buf[0]));
            if (!np) return false;
            buf->capacity = ns;
            buf->buf = np;
            lc.chars = buf->buf + buf->len;
            lc.capacity = buf->capacity - buf->len;
        }
        const CPUCell *c = self->cpu_cells + i;
        if (c->is_multicell) {
            if (c->x && multicell_char_columns(self->cpu_cells, self->xnum, i).start != i) continue;
            if (skip_multiline_non_zero_lines && c->y) {
                const CPUCell *above;
                // rows that are not known are assumed to continue the char
                if (!neighbour_row || !neighbour_row(neighbour_row_ctx, -1, &above)) continue;
                if (above && continues_multicell_char(above + i, c, c->y - 1u)) continue;
            }
        }
        if (!lc.chars[0]) {
            if (skip_zero_cells) continue;
            lc.chars[0] = ' ';
        }
        if (lc.chars[0] == '\t') {
            buf->len++;
            unsigned num_cells_to_skip_for_tab = lc.count > 1 ? lc.chars[1] : 0;
            while (num_cells_to_skip_for_tab && i + 1 < limit && cell_is_tab_filler(self->cpu_cells + i + 1)) {
                i++;
                num_cells_to_skip_for_tab--;
            }
        } else buf->len += include_cc ? lc.count : 1;
    }
    if (add_trailing_newline && !self->cpu_cells[self->xnum - 1].next_char_was_wrapped && buf->len < buf->capacity) buf->buf[buf->len++] = '\n';
    return true;
}

PyObject *
line_as_unicode(Line *self, bool skip_zero_cells, ANSIBuf *buf) {
    size_t before = buf->len;
    if (!unicode_in_range(self, 0, xlimit_for_line(self), true, false, skip_zero_cells, true, NULL, NULL, buf)) return PyErr_NoMemory();
    PyObject *ans = PyUnicode_FromKindAndData(PyUnicode_4BYTE_KIND, buf->buf + before, buf->len - before);
    buf->len = before;
    return ans;
}

static PyObject *
sprite_at(Line *self, PyObject *x) {
#define sprite_at_doc "[x] -> Return the sprite in the specified cell"
    unsigned long xval = PyLong_AsUnsignedLong(x);
    if (xval >= self->xnum) {
        PyErr_SetString(PyExc_IndexError, "Column number out of bounds");
        return NULL;
    }
    if (!self->render_cells) {
        PyErr_SetString(PyExc_ValueError, "This line has no render data");
        return NULL;
    }
    return Py_BuildValue("I", (unsigned int)self->render_cells[xval].sprite_idx);
}

static void
write_sgr(const char *val, ANSIBuf *output) {
#define W(c) output->buf[output->len++] = c
    W(0x1b);
    W('[');
    for (size_t i = 0; val[i] != 0 && i < 122; i++) W(val[i]);
    W('m');
#undef W
}

static void
write_hyperlink(hyperlink_id_type hid, ANSIBuf *output) {
#define W(c) output->buf[output->len++] = c
    const char *key = hid ? get_hyperlink_for_id(output->hyperlink_pool, hid, false) : NULL;
    // keys are of the form id:url, are valid UTF-8 and id cannot contain a colon
    const char *partition = key ? strchr(key, ':') : NULL;
    if (!partition) hid = 0;
    output->active_hyperlink_id = hid;
    W(0x1b);
    W(']');
    W('8');
    if (!hid) {
        W(';');
        W(';');
    } else {
        W(';');
        if (partition != key) {
            W('i');
            W('d');
            W('=');
            output->len += decode_utf8_string(key, (size_t)(partition - key), output->buf + output->len);
        }
        W(';');
        const char *url = partition + 1;
        output->len += decode_utf8_string(url, strlen(url), output->buf + output->len);
    }
    W(0x1b);
    W('\\');
#undef W
}

static void
write_mark(const char *mark, ANSIBuf *output) {
#define W(c) output->buf[output->len++] = c
    W(0x1b);
    W(']');
    W('1');
    W('3');
    W('3');
    W(';');
    for (size_t i = 0; mark[i] != 0 && i < 32; i++) W(mark[i]);
    W(0x1b);
    W('\\');
#undef W
}

static void
write_sgr_to_ansi_buf(ANSILineState *s, const char *val) {
    close_multicell(s);
    ensure_space_in_ansi_output_buf(s, 128);
    s->escape_code_written = true;
    write_sgr(val, s->output_buf);
}

static void
write_ch_to_ansi_buf(ANSILineState *s, char_type ch) {
    close_multicell(s);
    ensure_space_in_ansi_output_buf(s, 1);
    s->output_buf->buf[s->output_buf->len++] = ch;
}

static void
write_hyperlink_to_ansi_buf(ANSILineState *s, hyperlink_id_type hid) {
    close_multicell(s);
    ensure_space_in_ansi_output_buf(s, 2256);
    s->escape_code_written = true;
    write_hyperlink(hid, s->output_buf);
}

static void
write_mark_to_ansi_buf(ANSILineState *s, const char *m) {
    close_multicell(s);
    ensure_space_in_ansi_output_buf(s, 64);
    s->escape_code_written = true;
    write_mark(m, s->output_buf);
}

static void
write_ascii_to_ansi_buf(ANSILineState *s, const char *x) {
    const size_t n = strlen(x);
    ensure_space_in_ansi_output_buf(s, n);
    for (size_t i = 0; i < n; i++) s->output_buf->buf[s->output_buf->len++] = x[i];
    s->escape_code_written = true;
}

// The controls that differ from their defaults: BDSM, CSI ? 2501 and SCP
void
ansi_bidi_write_prefix(ANSILineState *s) {
    const LineAttrs a = {.val = s->bidi_prefix};
    s->bidi_prefix = 0;
    write_ascii_to_ansi_buf(s, "\x1b[8h");
    if (a.bidi_auto) write_ascii_to_ansi_buf(s, "\x1b[?2501h");
    if (a.bidi_rtl) write_ascii_to_ansi_buf(s, "\x1b[2 k");
}

void
ansi_bidi_close(ANSILineState *s) {
    const LineAttrs a = {.val = s->bidi_open};
    s->bidi_open = s->bidi_prefix = 0;
    write_ascii_to_ansi_buf(s, "\x1b[8l");
    if (a.bidi_auto) write_ascii_to_ansi_buf(s, "\x1b[?2501l");
    if (a.bidi_rtl) write_ascii_to_ansi_buf(s, "\x1b[0 k");
}

static index_type
continued_line_limit(const Line *self, ANSILineState *s, bool skip_multiline_non_zero_lines) {
    // The blank cells at the end of a line that continues on the next line are
    // written as well, so that a terminal writing the text wraps it at the
    // same place, rather than continuing the next line after the last
    // non-blank cell. Except when they are fewer than the cells of the char
    // at the start of the next line, which was wrapped as it did not fit in
    // them, as a terminal writing the text wraps it as well. They are also
    // not written when the next line is not known.
    const index_type xlimit = xlimit_for_line(self);
    if (xlimit == self->xnum) return xlimit;
    // When the cells before them are not written, as they continue a
    // multiline char written with the rows above, a terminal writing the text
    // is before those cells, so the blank cells are written to move past them
    const CPUCell *last = self->cpu_cells + xlimit - 1;
    if (xlimit && skip_multiline_non_zero_lines && last->is_multicell && last->y &&
        rows_continuing_multicell_char(s, self, multicell_char_columns(self->cpu_cells, self->xnum, xlimit - 1), -1, 1))
        return self->xnum;
    const CPUCell *below;
    if (!s->neighbour_row || !s->neighbour_row(s->neighbour_row_ctx, 1, &below) || !below) return xlimit;
    // The cells at the start of the next line continuing a multiline char
    // from this line are not written in it, so they are not a char that was wrapped
    if (below->is_multicell && below->y && continues_multicell_char(self->cpu_cells, below, below->y - 1u)) return self->xnum;
    const index_type width = below->is_multicell ? multicell_char_columns(below, self->xnum, 0).limit : 1;
    return self->xnum - xlimit < width ? xlimit : self->xnum;
}

// Writes the placements of images that start in the cells before column x, see ansi_placements_func. The pager places
// an image at the cursor, so one that starts in a cell after the first of a char that takes up more than one is placed
// after the char. One at the start of a row that continues the row above is written where the cursor waits to wrap,
// which the pager places at the start of the text after it, see window_handler.HandleGraphicsCommand().
static void
write_placements_before(ANSILineState *s, index_type x) {
    while (s->num_placements && s->placements->column < x) {
        close_multicell(s);
        write_ascii_to_ansi_buf(s, s->placements->cmd);
        s->placements++;
        s->num_placements--;
    }
}

// Writes the placements of images that start in the cells after the text of the line, at column x, with the default
// style and no hyperlink, moving the cursor to them with spaces, as the scrollback pager places images at the cursor
static void
write_placements_after_text(ANSILineState *s, index_type x) {
    if (!s->num_placements) return;
    if (s->output_buf->active_hyperlink_id) write_hyperlink_to_ansi_buf(s, 0);
    const CellStyle defaults = {0};
    if (!style_eq(&s->prev_style, &defaults)) {
        write_sgr_to_ansi_buf(s, "");
        s->prev_style = defaults;
    }
    while (s->num_placements) {
        for (; x < s->placements->column; x++) write_ch_to_ansi_buf(s, ' ');
        s->wrote_text = true;
        write_placements_before(s, x + 1);
    }
}

static void
finish_ansi_line(const Line *self, ANSILineState *s, bool continues_previous_line, bool continued) {
    if (continues_previous_line && !s->wrote_text) {
        // A terminal writing the text is at the end of the line above, which
        // continues on this line, until text is written for this line, so
        // that the line break after this line would be written in this line.
        // So write a space in its first blank cell, the cells before it are
        // not written, as they continue multiline chars written with the rows
        // above, and a terminal moves text written over them past them.
        for (index_type x = 0; x < self->xnum; x++) {
            if (!self->cpu_cells[x].ch_and_idx && !self->cpu_cells[x].is_multicell) {
                write_ch_to_ansi_buf(s, ' ');
                break;
            }
        }
    }
    s->previous_line_continued = continued;
}

bool
line_as_ansi(Line *self, ANSILineState *s, index_type start_at, index_type stop_before, char_type prefix_char, bool skip_multiline_non_zero_lines) {
    const bool continued = self->cpu_cells[self->xnum - 1].next_char_was_wrapped;
    s->limit = MIN(stop_before, continued ? continued_line_limit(self, s, skip_multiline_non_zero_lines) : xlimit_for_line(self));
    const bool continues_previous_line = s->previous_line_continued && start_at == 0;
    s->previous_line_continued = false;
    s->wrote_text = false;
    s->current_multicell_state = NULL;
    s->skipped_limit = 0;
    s->skipped_before_line = s->skipped_to_end_of_continued_line && start_at == 0;
    s->skipped_to_end_of_continued_line = false;
    s->escape_code_written = false;
    if (prefix_char) write_ch_to_ansi_buf(s, prefix_char);

    if (start_at == 0) {
        switch (self->attrs.prompt_kind) {
            case UNKNOWN_PROMPT_KIND: break;
            case PROMPT_START: write_mark_to_ansi_buf(s, "A"); break;
            case SECONDARY_PROMPT: write_mark_to_ansi_buf(s, "A;k=s"); break;
            case OUTPUT_START: write_mark_to_ansi_buf(s, "C"); break;
        }
    }
    // after the mark, so that output cut at the mark keeps it
    if (UNLIKELY(s->bidi_prefix)) ansi_bidi_write_prefix(s);
    if (s->limit <= start_at) {
        if (s->output_buf->active_hyperlink_id && start_at == 0 && !self->cpu_cells[0].hyperlink_id) write_hyperlink_to_ansi_buf(s, 0);
        write_placements_after_text(s, start_at);
        finish_ansi_line(self, s, continues_previous_line, continued && stop_before >= self->xnum);
        return s->escape_code_written;
    }

    const CellStyleTable *style_table = line_style_table(self);
    uint32_t prev_style_idx = UINT32_MAX;

    for (s->pos = start_at; s->pos < s->limit; s->pos++) {
        if (UNLIKELY(s->num_placements)) write_placements_before(s, s->pos + 1);
        if (s->output_buf->hyperlink_pool) {
            hyperlink_id_type hid = self->cpu_cells[s->pos].hyperlink_id;
            if (hid != s->output_buf->active_hyperlink_id) write_hyperlink_to_ansi_buf(s, hid);
        }
        const uint32_t style_idx = self->cpu_cells[s->pos].style_idx;
        if (style_idx != prev_style_idx) {
            // consecutive cells usually have the same style
            prev_style_idx = style_idx;
            const CellStyle *cs = style_table_get(style_table, style_idx);
            if (!style_eq(cs, &s->prev_style)) {
                const char *sgr = style_as_sgr(cs, &s->prev_style);
                if (*sgr) write_sgr_to_ansi_buf(s, sgr);
                s->prev_style = *cs;
            }
        }

        index_type num_cells_to_skip_for_tab = text_in_cell_ansi(s, self, s->pos, skip_multiline_non_zero_lines);
        const CPUCell *next = self->cpu_cells + s->pos + 1;
        while (num_cells_to_skip_for_tab && s->pos + 1 < s->limit && cell_is_tab_filler(next)) {
            num_cells_to_skip_for_tab--;
            s->pos++;
            next++;
        }
    }
    write_placements_after_text(s, s->limit);
    finish_ansi_line(self, s, continues_previous_line, continued && stop_before >= self->xnum);
    close_multicell(s);
    // A terminal writing the text of the next line moves the cursor past the cells not written at the end of this line
    s->skipped_to_end_of_continued_line = s->skipped_limit == self->xnum && self->cpu_cells[self->xnum - 1].next_char_was_wrapped;
    if (s->output_buf->active_hyperlink_id && s->limit < self->xnum && !self->cpu_cells[s->limit].hyperlink_id) write_hyperlink_to_ansi_buf(s, 0);
    return s->escape_code_written;
}

static PyObject *
as_ansi(Line *self, PyObject *a UNUSED) {
#define as_ansi_doc "Return the line's contents with ANSI (SGR) escape codes for formatting"
    if (!line_styles_are_valid(self)) return NULL;
    ANSIBuf output = {0};
    ANSILineState s = {.output_buf = &output};
    ansi_bidi_row_start(&s, self);
    line_as_ansi(self, &s, 0, self->xnum, 0, true);
    if (s.bidi_open) ansi_bidi_close(&s);
    PyObject *ans = PyUnicode_FromKindAndData(PyUnicode_4BYTE_KIND, output.buf, output.len);
    free(output.buf);
    return ans;
}

static PyObject *
last_char_has_wrapped_flag(Line *self, PyObject *a UNUSED) {
#define last_char_has_wrapped_flag_doc "Return True if the last cell of this line has the wrapped flags set"
    if (self->cpu_cells[self->xnum - 1].next_char_was_wrapped) { Py_RETURN_TRUE; }
    Py_RETURN_FALSE;
}

static PyObject *
set_wrapped_flag(Line *self, PyObject *is_wrapped) {
    self->cpu_cells[self->xnum - 1].next_char_was_wrapped = PyObject_IsTrue(is_wrapped);
    Py_RETURN_NONE;
}

static PyObject *
__repr__(Line *self) {
    RAII_ANSIBuf(buf);
    RAII_PyObject(s, line_as_unicode(self, false, &buf));
    if (s != NULL) return PyObject_Repr(s);
    return NULL;
}

static PyObject *
__str__(Line *self) {
    RAII_ANSIBuf(buf);
    return line_as_unicode(self, false, &buf);
}


static PyObject *
width(Line *self, PyObject *val) {
#define width_doc "width(x) -> the width of the character at x"
    unsigned long x = PyLong_AsUnsignedLong(val);
    if (x >= self->xnum) {
        PyErr_SetString(PyExc_ValueError, "Out of bounds");
        return NULL;
    }
    const CPUCell *c = self->cpu_cells + x;
    if (!cell_has_text(c)) return PyLong_FromUnsignedLong(0);
    unsigned long ans = 1;
    if (c->is_multicell) ans = c->x || c->y ? 0 : c->width;
    return PyLong_FromUnsignedLong(ans);
}

static PyObject *
add_combining_char(Line *self, PyObject *args) {
#define add_combining_char_doc "add_combining_char(x, ch) -> Add the specified character as a combining char to the specified cell."
    int new_char;
    unsigned int x;
    if (!PyArg_ParseTuple(args, "IC", &x, &new_char)) return NULL;
    if (x >= self->xnum) {
        PyErr_SetString(PyExc_ValueError, "Column index out of bounds");
        return NULL;
    }
    CPUCell *cell = self->cpu_cells + x;
    if (cell->is_multicell) {
        PyErr_SetString(PyExc_IndexError, "cannot set combining char in a multicell");
        return NULL;
    }
    RAII_ListOfChars(lc);
    text_in_cell(cell, self->text_cache, &lc);
    ensure_space_for_chars(&lc, lc.count + 1);
    lc.chars[lc.count++] = new_char;
    cell->ch_or_idx = tc_get_or_insert_chars_with_glyph(self->text_cache, &lc, cell_registered_glyph(cell, self->text_cache));
    cell->ch_is_idx = true;
    Py_RETURN_NONE;
}


static PyObject *
set_text(Line *self, PyObject *args) {
#define set_text_doc "set_text(src, offset, sz, cursor) -> Set the characters and attributes from the specified text and cursor"
    PyObject *src;
    Py_ssize_t offset, sz, limit;
    Cursor *cursor;
    int kind;
    void *buf;

    if (!PyArg_ParseTuple(args, "UnnO!", &src, &offset, &sz, &Cursor_Type, &cursor)) return NULL;
    if (!line_styles_are_valid(self)) return NULL;
    if (PyUnicode_READY(src) != 0) {
        PyErr_NoMemory();
        return NULL;
    }
    kind = PyUnicode_KIND(src);
    buf = PyUnicode_DATA(src);
    limit = offset + sz;
    if (PyUnicode_GET_LENGTH(src) < limit) {
        PyErr_SetString(PyExc_ValueError, "Out of bounds offset/sz");
        return NULL;
    }
    const uint32_t style_idx = style_table_intern_cached(line_style_table(self), &cursor->style, &cursor->style_idx);

    for (index_type i = cursor->x; offset < limit && i < self->xnum; i++, offset++) {
        self->cpu_cells[i] = (CPUCell){.style_idx = style_idx};
        self->cpu_cells[i].ch_or_idx = PyUnicode_READ(kind, buf, offset);
    }

    Py_RETURN_NONE;
}

static PyObject *
cursor_from(Line *self, PyObject *args) {
#define cursor_from_doc                                                                                                                                  \
    "cursor_from(x, y=0) -> Create a cursor object based on the formatting attributes at the specified x position. The y value of the cursor is set as " \
    "specified."
    unsigned int x, y = 0;
    Cursor *ans;
    if (!PyArg_ParseTuple(args, "I|I", &x, &y)) return NULL;
    if (!line_styles_are_valid(self)) return NULL;
    if (x >= self->xnum) {
        PyErr_SetString(PyExc_ValueError, "Out of bounds x");
        return NULL;
    }
    ans = alloc_cursor();
    if (ans == NULL) {
        PyErr_NoMemory();
        return NULL;
    }
    ans->x = x;
    ans->y = y;
    ans->style = *line_cell_style(self, x);

    return (PyObject *)ans;
}

void
line_clear_text(Line *self, unsigned int at, unsigned int num, char_type ch) {
    if (at + num > self->xnum) num = self->xnum > at ? self->xnum - at : 0;
    for (CPUCell *c = self->cpu_cells + at, *limit = c + num; c < limit; c++) *c = (CPUCell){.ch_or_idx = ch, .style_idx = c->style_idx};
}

static PyObject *
clear_text(Line *self, PyObject *args) {
#define clear_text_doc "clear_text(at, num, ch=BLANK_CHAR) -> Clear characters in the specified range, preserving formatting."
    unsigned int at, num;
    int ch = BLANK_CHAR;
    if (!PyArg_ParseTuple(args, "II|C", &at, &num, &ch)) return NULL;
    line_clear_text(self, at, num, ch);
    Py_RETURN_NONE;
}

void
line_apply_cursor(Line *self, const Cursor *cursor, unsigned int at, unsigned int num, bool clear_char) {
    const uint32_t style_idx = cursor_style_idx_in(line_style_table(self), cursor);
    if (clear_char) {
#if BLANK_CHAR != 0
#error This implementation is incorrect for BLANK_CHAR != 0
#endif
        if (at + num > self->xnum) { num = at < self->xnum ? self->xnum - at : 0; }
        fill_blank_cpu_cells(self->cpu_cells + at, num, style_idx);
        if (self->render_cells) memset(self->render_cells + at, 0, num * sizeof(RenderCell));
    } else {
        for (index_type i = at; i < self->xnum && i < at + num; i++) self->cpu_cells[i].style_idx = style_idx;
    }
}

static PyObject *
apply_cursor(Line *self, PyObject *args) {
#define apply_cursor_doc \
    "apply_cursor(cursor, at=0, num=1, clear_char=False) -> Apply the formatting attributes from cursor to the specified characters in this line."
    Cursor *cursor;
    unsigned int at = 0, num = 1;
    int clear_char = 0;
    if (!PyArg_ParseTuple(args, "O!|IIp", &Cursor_Type, &cursor, &at, &num, &clear_char)) return NULL;
    if (!line_styles_are_valid(self)) return NULL;
    line_apply_cursor(self, cursor, at, num, clear_char & 1);
    Py_RETURN_NONE;
}

static color_type
resolve_color(const ColorProfile *cp, color_type val, color_type defval) {
    switch (val & 0xff) {
        case 1: return cp->color_table[(val >> 8) & 0xff];
        case 2: return val >> 8;
        default: return defval;
    }
}

bool
colors_for_cell(Line *self, const ColorProfile *cp, index_type *x, color_type *fg, color_type *bg, bool *reversed) {
    if (*x >= self->xnum) return false;
    *x = multicell_char_columns(self->cpu_cells, self->xnum, *x).start;
    const CellStyle *st = line_cell_style(self, *x);
    *fg = resolve_color(cp, st->fg, *fg);
    *bg = resolve_color(cp, st->bg, *bg);
    if (st->attrs.reverse) {
        color_type t = *fg;
        *fg = *bg;
        *bg = t;
        *reversed = true;
    }
    return true;
}

char_type
line_get_char(Line *self, index_type at) {
    if (self->cpu_cells[at].ch_is_idx) {
        RAII_ListOfChars(lc);
        text_in_cell(self->cpu_cells + at, self->text_cache, &lc);
        if (self->cpu_cells[at].is_multicell && (self->cpu_cells[at].x || self->cpu_cells[at].y)) return 0;
        return lc.chars[0];
    } else return self->cpu_cells[at].ch_or_idx;
}


static void
line_set_char(Line *self, unsigned int at, uint32_t ch, Cursor *cursor, hyperlink_id_type hyperlink_id) {
    CellStyleTable *t = line_style_table(self);
    CPUCell *c = self->cpu_cells + at;
    CellStyle st = cursor ? cursor->style : *style_table_get(t, c->style_idx);
    *c = (CPUCell){0};
    cell_set_char(c, ch);
    c->hyperlink_id = hyperlink_id;
    if (OPT(underline_hyperlinks) == UNDERLINE_ALWAYS && hyperlink_id) {
        st.decoration_fg = ((OPT(url_color) & COL_MASK) << 8) | 2;
        st.attrs.decoration = OPT(url_style);
    }
    c->style_idx = style_table_intern(t, &st);
}

static PyObject *
set_char(Line *self, PyObject *args) {
#define set_char_doc                                                                                                                                           \
    "set_char(at, ch, width=1, cursor=None, hyperlink_id=0) -> Set the character at the specified cell. If cursor is not None, also set attributes from that " \
    "cursor."
    unsigned int at, width = 1;
    int ch;
    Cursor *cursor = NULL;
    unsigned int hyperlink_id = 0;

    if (!PyArg_ParseTuple(args, "IC|IO!I", &at, &ch, &width, &Cursor_Type, &cursor, &hyperlink_id)) return NULL;
    if (!line_styles_are_valid(self)) return NULL;
    if (at >= self->xnum) {
        PyErr_SetString(PyExc_ValueError, "Out of bounds");
        return NULL;
    }
    if (width != 1) {
        PyErr_SetString(PyExc_NotImplementedError, "TODO: Implement setting wide char");
        return NULL;
    }
    line_set_char(self, at, ch, cursor, hyperlink_id);
    Py_RETURN_NONE;
}

static PyObject *
set_attribute(Line *self, PyObject *args) {
#define set_attribute_doc "set_attribute(which, val) -> Set the attribute on all cells in the line."
    unsigned int val;
    char *which;
    if (!PyArg_ParseTuple(args, "sI", &which, &val)) return NULL;
    if (!line_styles_are_valid(self)) return NULL;
    if (!set_named_attribute_on_line(line_style_table(self), self->cpu_cells, self->render_cells, which, val, self->xnum)) {
        PyErr_SetString(PyExc_KeyError, "Unknown cell attribute");
        return NULL;
    }
    Py_RETURN_NONE;
}

static int
color_as_sgr(char *buf, size_t sz, unsigned long val, unsigned simple_code, unsigned aix_code, unsigned complex_code) {
    switch (val & 0xff) {
        case 1:
            val >>= 8;
            if (val < 16 && simple_code) { return snprintf(buf, sz, "%lu;", (val < 8) ? simple_code + val : aix_code + (val - 8)); }
            return snprintf(buf, sz, "%u:5:%lu;", complex_code, val);
        case 2: return snprintf(buf, sz, "%u:2:%lu:%lu:%lu;", complex_code, (val >> 24) & 0xff, (val >> 16) & 0xff, (val >> 8) & 0xff);
        default: return snprintf(buf, sz, "%u;", complex_code + 1); // reset
    }
}

static const char *
decoration_as_sgr(uint8_t decoration) {
    switch (decoration) {
        case 1: return "4;";
        case 2: return "4:2;";
        case 3: return "4:3;";
        case 4: return "4:4;";
        case 5: return "4:5;";
        default: return "24;";
    }
}


const char *
style_as_sgr(const CellStyle *cell, const CellStyle *prev) {
    static char buf[128];
#define SZ sizeof(buf) - (p - buf) - 2
#define P(s)                    \
    {                           \
        size_t len = strlen(s); \
        if (SZ > len) {         \
            memcpy(p, s, len);  \
            p += len;           \
        }                       \
    }
    char *p = buf;
#define CA cell->attrs
#define PA prev->attrs
    bool intensity_differs = CA.bold != PA.bold || CA.dim != PA.dim;
    if (intensity_differs) {
        if (CA.bold && CA.dim) {
            if (!PA.bold) P("1;");
            if (!PA.dim) P("2;");
        } else {
            P("22;");
            if (CA.bold) P("1;");
            if (CA.dim) P("2;");
        }
    }
    if (CA.italic != PA.italic) P(CA.italic ? "3;" : "23;");
    if (CA.reverse != PA.reverse) P(CA.reverse ? "7;" : "27;");
    if (CA.strike != PA.strike) P(CA.strike ? "9;" : "29;");
    if (CA.blink != PA.blink) P(CA.blink ? "5;" : "25;");
    if (cell->fg != prev->fg) p += color_as_sgr(p, SZ, cell->fg, 30, 90, 38);
    if (cell->bg != prev->bg) p += color_as_sgr(p, SZ, cell->bg, 40, 100, 48);
    if (cell->decoration_fg != prev->decoration_fg) p += color_as_sgr(p, SZ, cell->decoration_fg, 0, 0, DECORATION_FG_CODE);
    if (CA.decoration != PA.decoration) P(decoration_as_sgr(CA.decoration));
#undef PA
#undef CA
#undef P
#undef SZ
    if (p > buf) *(p - 1) = 0; // remove trailing semi-colon
    *p = 0;                    // ensure string is null-terminated
    return buf;
}


static Py_ssize_t
__len__(PyObject *self) {
    return (Py_ssize_t)(((Line *)self)->xnum);
}

static int
__eq__(Line *a, Line *b) {
    if (a->xnum != b->xnum) return false;
    if (a->text_cache == b->text_cache) return memcmp(a->cpu_cells, b->cpu_cells, sizeof(CPUCell) * a->xnum) == 0;
    // Lines from different screens, compare styles by value
    const CellStyleTable *ta = line_style_table(a), *tb = line_style_table(b);
    for (index_type x = 0; x < a->xnum; x++) {
        CPUCell ca = a->cpu_cells[x], cb = b->cpu_cells[x];
        if (!style_eq(style_table_get(ta, ca.style_idx), style_table_get(tb, cb.style_idx))) return false;
        ca.style_idx = 0;
        cb.style_idx = 0;
        if (memcmp(&ca, &cb, sizeof(ca)) != 0) return false;
    }
    return true;
}

bool
line_has_mark(Line *line, uint16_t mark) {
    for (index_type x = 0; x < line->xnum; x++) {
        const uint16_t m = line->render_cells ? line->render_cells[x].mark : 0;
        if (m && (!mark || mark == m)) return true;
    }
    return false;
}

static void
report_marker_error(PyObject *marker) {
    if (!PyObject_HasAttrString(marker, "error_reported")) {
        PyErr_Print();
        if (PyObject_SetAttrString(marker, "error_reported", Py_True) != 0) PyErr_Clear();
    } else PyErr_Clear();
}

static void
apply_mark(Line *line, const uint16_t mark, index_type *cell_pos, unsigned int *match_pos) {
#define MARK \
    { line->render_cells[x].mark = mark; }
    index_type x = *cell_pos;
    MARK;
    (*match_pos)++;
    RAII_ListOfChars(lc);
    text_in_cell(line->cpu_cells + x, line->text_cache, &lc);
    if (lc.chars[0]) {
        if (lc.chars[0] == '\t') {
            unsigned num_cells_to_skip_for_tab = lc.count > 1 ? lc.chars[1] : 0;
            while (num_cells_to_skip_for_tab && x + 1 < line->xnum && cell_is_tab_filler(line->cpu_cells + x + 1)) {
                x++;
                num_cells_to_skip_for_tab--;
                MARK;
            }
        } else if (line->cpu_cells[x].is_multicell) {
            *match_pos += lc.count - 1;
            index_type x_limit = MIN(line->xnum, x + mcd_x_limit(line->cpu_cells + x));
            for (; x < x_limit; x++) { MARK; }
            x--;
        } else {
            *match_pos += lc.count - 1;
        }
    }
    *cell_pos = x + 1;
#undef MARK
}

static void
apply_marker(PyObject *marker, Line *line, const PyObject *text) {
    unsigned int l = 0, r = 0, col = 0, match_pos = 0;
    PyObject *pl = PyLong_FromVoidPtr(&l), *pr = PyLong_FromVoidPtr(&r), *pcol = PyLong_FromVoidPtr(&col);
    if (!pl || !pr || !pcol) {
        PyErr_Clear();
        return;
    }
    PyObject *iter = PyObject_CallFunctionObjArgs(marker, text, pl, pr, pcol, NULL);
    Py_DECREF(pl);
    Py_DECREF(pr);
    Py_DECREF(pcol);

    if (iter == NULL) {
        report_marker_error(marker);
        return;
    }
    PyObject *match;
    index_type x = 0;
    while ((match = PyIter_Next(iter)) && x < line->xnum) {
        Py_DECREF(match);
        while (match_pos < l && x < line->xnum) { apply_mark(line, 0, &x, &match_pos); }
        uint16_t am = (col & MARK_MASK);
        while (x < line->xnum && match_pos <= r) { apply_mark(line, am, &x, &match_pos); }
    }
    Py_DECREF(iter);
    while (x < line->xnum) line->render_cells[x++].mark = 0;
    if (PyErr_Occurred()) report_marker_error(marker);
}

void
mark_text_in_line(PyObject *marker, Line *line, ANSIBuf *buf) {
    if (!line->render_cells) return; // marks are render data
    if (!marker) {
        for (index_type i = 0; i < line->xnum; i++) line->render_cells[i].mark = 0;
        return;
    }
    PyObject *text = line_as_unicode(line, false, buf);
    if (PyUnicode_GET_LENGTH(text) > 0) {
        apply_marker(marker, line, text);
    } else {
        for (index_type i = 0; i < line->xnum; i++) line->render_cells[i].mark = 0;
    }
    Py_DECREF(text);
}

// The rows around the line being written by as_text_generic(), see ANSILineState
typedef struct GenericNeighbourRows {
    void *container;
    container_row_func *row_cells;
    int y;
} GenericNeighbourRows;

static bool
generic_neighbour_row(void *ctx, int dy, const CPUCell **cells) {
    const GenericNeighbourRows *r = ctx;
    return r->row_cells(r->container, r->y + dy, cells);
}

PyObject *
as_text_generic(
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
    bool continues_previous) {
#define APPEND(x)                                                           \
    {                                                                       \
        PyObject *retval = PyObject_CallFunctionObjArgs(callback, x, NULL); \
        if (!retval) return NULL;                                           \
        Py_DECREF(retval);                                                  \
    }
#define APPEND_AND_DECREF(x)                                                \
    {                                                                       \
        if (x == NULL) {                                                    \
            if (PyErr_Occurred()) return NULL;                              \
            Py_RETURN_NONE;                                                 \
        }                                                                   \
        PyObject *retval = PyObject_CallFunctionObjArgs(callback, x, NULL); \
        Py_CLEAR(x);                                                        \
        if (!retval) return NULL;                                           \
        Py_DECREF(retval);                                                  \
    }
    PyObject *callback;
    // continues_previous: the output is appended to that of the lines above, so a bidi paragraph it opened stays open, see
    // ansi_bidi_continue(). hyperlink_above: the hyperlink left open by the output of the lines above, which the output then
    // continues or closes. continued_by_next: the output of the lines below is appended to it, so a paragraph they continue is
    // left open. with_placements: the ANSI text places the images in the lines, for containers that have placements.
    int as_ansi = 0, insert_wrap_markers = 0, continues_previous_arg = 0, continued_by_next = 0, with_placements = 0;
    if (!PyArg_ParseTuple(args, "O|ppppp", &callback, &as_ansi, &insert_wrap_markers, &continues_previous_arg, &continued_by_next, &with_placements))
        return NULL;
    RAII_ALLOC(PagerPlacement, placement_items, NULL);
    size_t num_placements = 0, next_placement = 0;
    int32_t first_row = 0;
    if (as_ansi && with_placements && placements) num_placements = placements(container, lines, &placement_items, &first_row);
    PyObject *t = NULL;
    RAII_PyObject(nl, PyUnicode_FromString("\n"));
    RAII_PyObject(cr, PyUnicode_FromString("\r"));
    RAII_PyObject(sgr_reset, PyUnicode_FromString("\x1b[m"));
    if (nl == NULL || cr == NULL || sgr_reset == NULL) return NULL;
    GenericNeighbourRows neighbours = {.container = container, .row_cells = row_cells};
    ANSILineState s = {.output_buf = ansibuf, .neighbour_row = generic_neighbour_row, .neighbour_row_ctx = &neighbours};
    ansibuf->active_hyperlink_id = as_ansi && hyperlink_above && (continues_previous || continues_previous_arg) ? hyperlink_above(container) : 0;
    // before any line is got, as the lines may be views that reading the lines above changes
    if (as_ansi && bidi_above && lines) ansi_bidi_continue(&s, bidi_above(container), continues_previous || continues_previous_arg);
    bool need_newline = false, last_continued = false;
    int tab_dy;
    index_type tab_x;
    for (index_type y = 0; y < lines; y++) {
        Line *line = get_line(container, y);
        if (!line) {
            if (PyErr_Occurred()) return NULL;
            break;
        }
        if (need_newline) APPEND(nl);
        const bool continues = y > 0 || continues_previous || continues_previous_arg;
        ansibuf->len = 0;
        if (as_ansi) {
            // less has a bug where it resets colors when it sees a \r, so work
            // around it by resetting SGR at the start of every line. This is
            // pretty sad performance wise, but I guess it will remain as it
            // makes writing pagers easier.
            // see https://github.com/kovidgoyal/kitty/issues/2381
            zero_at_ptr(&s.prev_style);
            ansi_bidi_row_start(&s, line);
            neighbours.y = (int)y;
            if (UNLIKELY(num_placements)) {
                // the placements that start in the line
                const int32_t row = first_row + (int32_t)y;
                while (next_placement < num_placements && placement_items[next_placement].row < row) next_placement++;
                s.placements = placement_items + next_placement;
                for (s.num_placements = 0; next_placement < num_placements && placement_items[next_placement].row == row; next_placement++) s.num_placements++;
            }
            if (!y && (continues_previous || continues_previous_arg)) {
                // The output continues that of the line above, which can
                // continue on this line, and end with cells not written, as
                // they continue a multiline char written with the rows above it
                const CPUCell *above, *above2;
                s.previous_line_continued = generic_neighbour_row(&neighbours, -1, &above) && above && above[line->xnum - 1].next_char_was_wrapped;
                if (s.previous_line_continued) {
                    const CPUCell *last = above + line->xnum - 1;
                    // rows that are not known are assumed to continue the char, as in line_as_ansi()
                    s.skipped_to_end_of_continued_line =
                        last->is_multicell && last->y &&
                        (!generic_neighbour_row(&neighbours, -2, &above2) || (above2 && continues_multicell_char(above2 + line->xnum - 1, last, last->y - 1u)));
                }
            }
            const index_type tab_cells =
                continues && !s.num_placements ? cells_of_tab_from_lines_above(line, generic_neighbour_row, &neighbours, &tab_dy, &tab_x) : 0;
            // The rows above the first line are written before it only when the output continues theirs
            line_as_ansi(line, &s, tab_cells, line->xnum, 0, continues);
            // the paragraph is cut by the end of the lines unless the output below continues it
            ansi_bidi_row_end(&s, line->cpu_cells[line->xnum - 1].next_char_was_wrapped && (y + 1 < lines || continued_by_next));
            t = PyUnicode_FromKindAndData(PyUnicode_4BYTE_KIND, ansibuf->buf, ansibuf->len);
            if (t && ansibuf->len > 0) APPEND(sgr_reset);
        } else {
            neighbours.y = (int)y;
            index_type limit = xlimit_for_line(line);
            const CPUCell *below;
            if (limit < line->xnum && line->cpu_cells[line->xnum - 1].next_char_was_wrapped && generic_neighbour_row(&neighbours, 1, &below))
                limit = limit_of_wrapped_line(line, limit, below);
            // As for ANSI text, the rows above the first line are written before it only when the output continues theirs
            const index_type tab_cells = continues ? cells_of_tab_from_lines_above(line, generic_neighbour_row, &neighbours, &tab_dy, &tab_x) : 0;
            if (!unicode_in_range(line, tab_cells, limit, true, false, false, continues, generic_neighbour_row, &neighbours, ansibuf)) return PyErr_NoMemory();
            t = PyUnicode_FromKindAndData(PyUnicode_4BYTE_KIND, ansibuf->buf, ansibuf->len);
        }
        APPEND_AND_DECREF(t);
        if (insert_wrap_markers) APPEND(cr);
        last_continued = line->cpu_cells[line->xnum - 1].next_char_was_wrapped;
        need_newline = !last_continued;
    }
    // A paragraph cut by a line that could not be got
    if (s.bidi_open && !(continued_by_next && last_continued)) {
        ansibuf->len = 0;
        ansi_bidi_close(&s);
        t = PyUnicode_FromKindAndData(PyUnicode_4BYTE_KIND, ansibuf->buf, ansibuf->len);
        APPEND_AND_DECREF(t);
    }
    if (need_newline && add_trailing_newline) APPEND(nl);
    if (ansibuf->active_hyperlink_id) {
        ansibuf->active_hyperlink_id = 0;
        t = PyUnicode_FromString("\x1b]8;;\x1b\\");
        APPEND_AND_DECREF(t);
    }
    Py_RETURN_NONE;
#undef APPEND
#undef APPEND_AND_DECREF
}

// Boilerplate {{{
static PyObject *copy_char(Line *self, PyObject *args);
#define copy_char_doc "copy_char(src, to, dest) -> Copy the character at src to the character dest in the line `to`"

#define hyperlink_ids_doc "hyperlink_ids() -> Tuple of hyper link ids at every cell"
static PyObject *
hyperlink_ids(Line *self, PyObject *args UNUSED) {
    PyObject *ans = PyTuple_New(self->xnum);
    for (index_type x = 0; x < self->xnum; x++) { PyTuple_SET_ITEM(ans, x, PyLong_FromUnsignedLong(self->cpu_cells[x].hyperlink_id)); }
    return ans;
}

static PyObject *richcmp(PyObject *obj1, PyObject *obj2, int op);


static PySequenceMethods sequence_methods = {.sq_length = __len__, .sq_item = (ssizeargfunc)text_at};

static PyMethodDef methods[] = {
    METHOD(add_combining_char, METH_VARARGS) METHOD(set_text, METH_VARARGS) METHOD(cursor_from, METH_VARARGS) METHOD(apply_cursor, METH_VARARGS)
        METHOD(clear_text, METH_VARARGS) METHOD(copy_char, METH_VARARGS) METHOD(set_char, METH_VARARGS) METHOD(set_attribute, METH_VARARGS)
            METHOD(as_ansi, METH_NOARGS) METHOD(last_char_has_wrapped_flag, METH_NOARGS) METHODB(set_wrapped_flag, METH_O),
    METHOD(hyperlink_ids, METH_NOARGS) METHOD(width, METH_O) METHOD(url_start_at, METH_O) METHOD(url_end_at, METH_VARARGS) METHOD(sprite_at, METH_O)

        {NULL} /* Sentinel */
};

PyTypeObject Line_Type = {
    PyVarObject_HEAD_INIT(NULL, 0).tp_name = "fast_data_types.Line",
    .tp_basicsize = sizeof(Line),
    .tp_dealloc = (destructor)dealloc,
    .tp_repr = (reprfunc)__repr__,
    .tp_str = (reprfunc)__str__,
    .tp_as_sequence = &sequence_methods,
    .tp_flags = Py_TPFLAGS_DEFAULT,
    .tp_richcompare = richcmp,
    .tp_doc = "Lines",
    .tp_methods = methods,
};

Line *
alloc_line(TextCache *tc) {
    Line *ans = (Line *)Line_Type.tp_alloc(&Line_Type, 0);
    if (ans) ans->text_cache = tc_incref(tc);
    return ans;
}

static PyObject *
richcmp(PyObject *obj1, PyObject *obj2, int op) {
    // Like RICHCMP() but fails for copies whose formatting is no longer valid
    if (op != Py_EQ && op != Py_NE) Py_RETURN_NOTIMPLEMENTED;
    if (!PyObject_TypeCheck(obj1, &Line_Type) || !PyObject_TypeCheck(obj2, &Line_Type)) Py_RETURN_FALSE;
    Line *a = (Line *)obj1, *b = (Line *)obj2;
    if (!line_styles_are_valid(a) || !line_styles_are_valid(b)) return NULL;
    const bool eq = __eq__(a, b);
    return Py_NewRef((op == Py_EQ) == eq ? Py_True : Py_False);
}

INIT_TYPE(Line)
// }}}

static PyObject *
copy_char(Line *self, PyObject *args) {
    unsigned int src, dest;
    Line *to;
    if (!PyArg_ParseTuple(args, "IO!I", &src, &Line_Type, &to, &dest)) return NULL;
    if (!line_styles_are_valid(self) || !line_styles_are_valid(to)) return NULL;
    if (src >= self->xnum || dest >= to->xnum) {
        PyErr_SetString(PyExc_ValueError, "Out of bounds");
        return NULL;
    }
    COPY_CELL(self, src, to, dest);
    if (self->text_cache != to->text_cache) remap_style_idx_range(line_style_table(to), line_style_table(self), to->cpu_cells + dest, 1);
    Py_RETURN_NONE;
}

bool
cells_have_multiline_chars(const CPUCell *cells, index_type count) {
    // Returns true if any cell has scale > 1. Hot path, so treat the cells as an
    // array of uint32 and AND with a mask selecting the bits of scale that are
    // set only when scale >= 2. Blocks of BLOCK cells are a whole number of
    // words with a repeating mask pattern, so the inner loop has contiguous
    // loads the compiler vectorizes. The mask is derived from the CPUCell
    // layout and is constant folded.
    enum { WORDS_PER_CELL = sizeof(CPUCell) / sizeof(uint32_t), BLOCK = 8, BLOCK_WORDS = BLOCK * WORDS_PER_CELL };
    static_assert(sizeof(CPUCell) % sizeof(uint32_t) == 0, "CPUCell size must be a multiple of 4");
    const CPUCell mask_cell = {.scale = 6};
    uint32_t cell_mask[WORDS_PER_CELL], mask[BLOCK_WORDS];
    memcpy(cell_mask, &mask_cell, sizeof(cell_mask));
    for (unsigned i = 0; i < BLOCK_WORDS; i++) mask[i] = cell_mask[i % WORDS_PER_CELL];
    uint32_t acc = 0;
    index_type x = 0;
    for (; x + BLOCK <= count; x += BLOCK) {
        uint32_t w[BLOCK_WORDS];
        memcpy(w, cells + x, sizeof(w));
        for (unsigned i = 0; i < BLOCK_WORDS; i++) acc |= w[i] & mask[i];
    }
    for (; x < count; x++) acc |= cells[x].scale & 6u;
    return acc != 0;
}
