/*
 * strip-ansi.c
 * Copyright (C) 2026 Kovid Goyal <kovid at kovidgoyal.net>
 *
 * Distributed under terms of the GPL3 license.
 */

#include "strip-ansi.h"

// The sequence starting at an ESC, with the part of it that is text
typedef struct {
    size_t len, keep, keep_len;
} Sequence;

// OSC 66 ; metadata ; text BEL. The text is kept only when the metadata has no
// x or y, as the text is written once, by the cells with no x or y.
static bool
sized_text(const char *s, size_t sz, size_t p, bool keep_text, Sequence *ans) {
    size_t i = p + 5;
    while (i < sz && s[i] != ';' && !(keep_text && (s[i] == 'x' || s[i] == 'y'))) i++;
    if (i >= sz || s[i] != ';') return false;
    const size_t text = ++i;
    while (i < sz && s[i] != '\a' && s[i] != 0x1b && s[i] != '\n') i++;
    if (i >= sz || s[i] != '\a') return false;
    *ans = (Sequence){.len = i + 1 - p, .keep = text, .keep_len = keep_text ? i - text : 0};
    return true;
}

static bool
sequence_at(const char *s, size_t sz, size_t p, Sequence *ans) {
    if (sz - p < 3) return false;
    *ans = (Sequence){0};
    const char *a = s + p + 2;
    const size_t left = sz - p - 2;
    switch (s[p + 1]) {
        case '[': {
            size_t i = 0;
            while (i < left && (('0' <= a[i] && a[i] <= '9') || a[i] == ';' || a[i] == ':')) i++;
            if (i < left && a[i] == 'm') ans->len = i + 3;
            else if (left >= 2 && a[0] == '8' && (a[1] == 'h' || a[1] == 'l')) ans->len = 4;
            else if (left >= 6 && memcmp(a, "?2501", 5) == 0 && (a[5] == 'h' || a[5] == 'l')) ans->len = 8;
            else if (left >= 3 && (a[0] == '0' || a[0] == '2') && a[1] == ' ' && a[2] == 'k') ans->len = 5;
            return ans->len != 0;
        }
        case ']': {
            if (left >= 3 && memcmp(a, "66;", 3) == 0) {
                if (sized_text(s, sz, p, true, ans) || sized_text(s, sz, p, false, ans)) return true;
            }
            // any other OSC, terminated by ST on the same line
            // Look for newlines only up to each ESC, as a wrapped line can be very long
            const char *end = s + sz, *scanned = a;
            for (const char *q = a; (q = memchr(q, 0x1b, end - q)); q++) {
                if (memchr(scanned, '\n', q - scanned)) return false;
                scanned = q;
                if (q + 1 < end && q[1] == '\\') {
                    ans->len = q + 2 - (s + p);
                    return true;
                }
            }
            return false;
        }
    }
    return false;
}

static size_t
remove_wrap_markers(char *buf, size_t sz) {
    char *dest = memchr(buf, '\r', sz);
    if (!dest) return sz;
    const char *src = dest + 1, *end = buf + sz;
    while (src < end) {
        const char *marker = memchr(src, '\r', end - src);
        const size_t n = (marker ? marker : end) - src;
        memmove(dest, src, n);
        dest += n;
        src += n + 1;
    }
    return dest - buf;
}

static size_t
remove_escape_codes(char *buf, size_t sz) {
    // Everything before dest is output and everything from start is unread input
    char *dest = buf;
    size_t start = 0, pos = 0;
#define emit(from, n)                   \
    {                                   \
        memmove(dest, buf + (from), n); \
        dest += (n);                    \
    }
    while (pos < sz) {
        const char *esc = memchr(buf + pos, 0x1b, sz - pos);
        if (!esc) break;
        const size_t p = esc - buf;
        Sequence s;
        // A space followed by moving back over it is removed
        if (p > start && buf[p - 1] == ' ' && sz - p >= 3 && buf[p + 1] == '[' && buf[p + 2] == 'D') {
            emit(start, p - 1 - start);
            start = pos = p + 3;
        } else if (sequence_at(buf, sz, p, &s)) {
            emit(start, p - start);
            emit(s.keep, s.keep_len);
            start = pos = p + s.len;
        } else pos = p + 1;
    }
    emit(start, sz - start);
#undef emit
    return dest - buf;
}

size_t
strip_kitty_ansi_bytes(char *buf, size_t sz, bool escape_codes, bool wrap_markers) {
    // wrap markers go first, as they can be anywhere, including inside escape codes
    if (wrap_markers) sz = remove_wrap_markers(buf, sz);
    if (escape_codes) sz = remove_escape_codes(buf, sz);
    return sz;
}

static PyObject *
strip_kitty_ansi(PyObject *self UNUSED, PyObject *text) {
    if (!PyUnicode_Check(text)) {
        PyErr_SetString(PyExc_TypeError, "text must be a str");
        return NULL;
    }
    const Py_ssize_t esc = PyUnicode_FindChar(text, 0x1b, 0, PyUnicode_GET_LENGTH(text), 1);
    if (esc == -2) return NULL;
    if (esc == -1) return PyUnicode_FromObject(text);
    RAII_PyObject(utf8, PyUnicode_AsEncodedString(text, "utf-8", "surrogatepass"));
    if (!utf8) return NULL;
    char *buf = PyBytes_AS_STRING(utf8);
    const size_t sz = strip_kitty_ansi_bytes(buf, PyBytes_GET_SIZE(utf8), true, false);
    return PyUnicode_DecodeUTF8(buf, sz, "surrogatepass");
}

static PyMethodDef module_methods[] = {
    METHODB(strip_kitty_ansi, METH_O), {NULL, NULL, 0, NULL} /* Sentinel */
};

bool
init_strip_ansi(PyObject *module) {
    return PyModule_AddFunctions(module, module_methods) == 0;
}
