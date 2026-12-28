/*
 * strip-ansi.h
 * Copyright (C) 2026 Kovid Goyal <kovid at kovidgoyal.net>
 *
 * Distributed under terms of the GPL3 license.
 */

#pragma once

#include "data-types.h"

// Remove the wrap markers and/or the escape codes written by kitty's ANSI
// output routines from the UTF-8 in buf, in place, returning the new size. Not
// suitable for stripping general escape codes. Must match tools/vt/strip_ansi.go,
// both are tested with kitty_tests/strip_ansi_tests.json
size_t strip_kitty_ansi_bytes(char *buf, size_t sz, bool escape_codes, bool wrap_markers);
