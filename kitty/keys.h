/*
 * keys.h
 * Copyright (C) 2021 Kovid Goyal <kovid at kovidgoyal.net>
 *
 * Distributed under terms of the GPL3 license.
 */


#pragma once
#include "data-types.h"
#include "glfw-wrapper.h"
#include <limits.h>

#define KEY_BUFFER_SIZE 256
#define SEND_TEXT_TO_CHILD INT_MIN
#define debug debug_input
// The progressive enhancement flag of the keyboard protocol to report the
// serials and times of key events
#define KEY_ENCODING_REPORT_SERIALS 32u
// All the flags kitty supports, it ignores and does not report others, so
// that programs can detect support for flags by querying them
#define KEY_ENCODING_SUPPORTED_FLAGS 0x3fu

// The serial and time to report with a key event, when the flag
// KEY_ENCODING_REPORT_SERIALS is set. reported is set when they were included
// in the encoded event, that is, when it was encoded as an escape code.
typedef struct KeyEventReport {
    uint32_t serial;
    unsigned long long time_us;
    bool reported;
} KeyEventReport;

int encode_glfw_key_event(const GLFWkeyevent *e, const bool cursor_key_mode, const unsigned flags, KeyEventReport *report, char *output);

bool is_modifier_key(const uint32_t key);
