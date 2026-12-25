/*
 * cocoa_window.h
 * Copyright (C) 2024 Kovid Goyal <kovid at kovidgoyal.net>
 *
 * Distributed under terms of the GPL3 license.
 */

#pragma once

#include "data-types.h"

typedef enum {
    PREFERENCES_WINDOW,
    NEW_OS_WINDOW,
    APPLICATION_REOPEN,
    NEW_OS_WINDOW_WITH_WD,
    NEW_TAB_WITH_WD,
    CLOSE_OS_WINDOW,
    CLOSE_TAB,
    NEW_TAB,
    NEXT_TAB,
    PREVIOUS_TAB,
    DETACH_TAB,
    LAUNCH_URLS,
    NEW_WINDOW,
    CLOSE_WINDOW,
    RESET_TERMINAL,
    CLEAR_TERMINAL_AND_SCROLLBACK,
    CLEAR_SCROLLBACK,
    CLEAR_SCREEN,
    CLEAR_LAST_COMMAND,
    RELOAD_CONFIG,
    TOGGLE_MACOS_SECURE_KEYBOARD_ENTRY,
    MACOS_CYCLE_THROUGH_OS_WINDOWS,
    MACOS_CYCLE_THROUGH_OS_WINDOWS_BACKWARDS,
    SEARCH_SCROLLBACK,
    TOGGLE_FULLSCREEN,
    OPEN_KITTY_WEBSITE,
    HIDE,
    HIDE_OTHERS,
    MINIMIZE,
    QUIT,
    PASTE_FROM_CLIPBOARD,
    COPY_OR_NOOP,
    USER_MENU_ACTION,
    COCOA_NOTIFICATION_UNTRACKED,

    NUM_COCOA_PENDING_ACTIONS
} CocoaPendingAction;

void cocoa_focus_window(void *w);
long cocoa_window_number(void *w);
void cocoa_application_lifecycle_event(bool);
void cocoa_recreate_global_menu(void);
void cocoa_system_beep(const char *);
void cocoa_set_activation_policy(bool);
bool cocoa_alt_option_key_pressed(unsigned long);
void cocoa_toggle_secure_keyboard_entry(void);
void cocoa_hide(void);
void cocoa_clear_global_shortcuts(void);
void cocoa_hide_others(void);
void cocoa_minimize(void *w);
void cocoa_set_uncaught_exception_handler(void);
void cocoa_update_menu_bar_title(PyObject *);
size_t cocoa_get_workspace_ids(void *w, size_t *workspace_ids, size_t array_sz);
monotonic_t cocoa_cursor_blink_interval(void);
bool cocoa_render_line_of_text(const char *text, const color_type fg, const color_type bg, uint8_t *rgba_output, const size_t width, const size_t height);
size_t cocoa_text_width_for_single_line(const char *text, const size_t height);
extern uint8_t *render_single_ascii_char_as_mask(const char ch, size_t *result_width, size_t *result_height);
void get_cocoa_key_equivalent(uint32_t, int, char *key, size_t key_sz, int *);
void set_cocoa_pending_action(CocoaPendingAction action, const char *);
bool is_cocoa_action_blocked_by_modal_popup(CocoaPendingAction action);
void cocoa_report_live_notifications(const char *ident);
void cocoa_set_dock_badge(const char *label);
void cocoa_clear_dock_badge_if_set(void);
bool cocoa_yield_reopen_to_other_instance(void);

#ifdef __OBJC__
// Objective-C exceptions must not unwind through C code, as that leaves it in
// an inconsistent state. Functions called from C code catch and log them using
// these macros, see GLFW_GUARD_BEGIN in glfw/cocoa_platform.h for details. Use
// COCOA_PY_GUARD_END in functions called from Python, it additionally sets a
// Python exception. Use as:
//     COCOA_GUARD_BEGIN; ... function body ... COCOA_GUARD_END(return value on exception);
void cocoa_log_exception(id exception, const char *where, bool log, bool set_python_error);
#define COCOA_GUARD_BEGIN @try {
#define COCOA_GUARD_END_(set_python_error, ...)                                                          \
    }                                                                                                    \
    @catch (id cocoa_guard_exception) {                                                                  \
        static unsigned cocoa_guard_reports = 0;                                                         \
        cocoa_log_exception(cocoa_guard_exception, __func__, cocoa_guard_reports < 8, set_python_error); \
        if (cocoa_guard_reports < 8) cocoa_guard_reports++;                                              \
        return __VA_ARGS__;                                                                              \
    }
#define COCOA_GUARD_END(...) COCOA_GUARD_END_(false, __VA_ARGS__)
#define COCOA_PY_GUARD_END(...) COCOA_GUARD_END_(true, __VA_ARGS__)
#endif
