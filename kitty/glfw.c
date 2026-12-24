/*
 * Copyright (C) 2016 Kovid Goyal <kovid at kovidgoyal.net>
 *
 * Distributed under terms of the GPL3 license.
 */

#include "state.h"
#include "gpu.h"
#include "cleanup.h"
#include "monotonic.h"
#include "dnd.h"
#include "charsets.h"
#include "control-codes.h"
#include "startup-timing.h"
#include <structmember.h>
#include "glfw-wrapper.h"
#ifdef __APPLE__
#include "cocoa_window.h"
#else
#include "freetype_render_ui_text.h"
#endif

static bool glfw_is_loaded = false;
#define debug debug_rendering

typedef struct mouse_cursor {
    GLFWcursor *glfw;
    bool initialized, is_custom;
} mouse_cursor;

static mouse_cursor cursors[GLFW_INVALID_CURSOR + 1] = {0};

static int
default_swap_interval(void) {
    // On Wayland, syncing to the monitor is done using frame callbacks, a swap
    // interval would block rendering indefinitely when the window is hidden.
    return OPT(render_interval.sync_to_monitor) && !global_state.is_wayland ? 1 : 0;
}

// Must be called with the surface current
static void
apply_swap_interval(gpu_surface_t surface, int val) {
    if (val < 0) val = default_swap_interval();
    gpu_surface_set_swap_interval(surface, val);
}

// GPU surfaces {{{
static void
native_window_for_gpu(GLFWwindow *w, GPUNativeWindow *ans) {
#ifdef __APPLE__
    *ans = (GPUNativeWindow){.platform = GPU_PLATFORM_COCOA, .handle = w ? glfwGetCocoaView(w) : NULL};
#else
    if (global_state.is_wayland) {
        *ans = (GPUNativeWindow){.platform = GPU_PLATFORM_WAYLAND, .display = glfwGetWaylandDisplay(), .handle = w ? glfwGetWaylandWindow(w) : NULL};
    } else {
        *ans = (GPUNativeWindow){.platform = GPU_PLATFORM_X11, .display = glfwGetX11Display(), .screen = -1, .x11_window = w ? glfwGetX11Window(w) : 0};
    }
#endif
}

static GPUSurfaceConfig
gpu_surface_config(bool transparent) {
    return (GPUSurfaceConfig){
        .transparent = transparent,
        // Request SRGB output buffer
        // Prevents kitty from starting on Wayland + NVIDIA, sigh: https://github.com/kovidgoyal/kitty/issues/7021
        // Remove after https://github.com/NVIDIA/egl-wayland/issues/85 is fixed.
        // Also apparently mesa has introduced a bug with sRGB surfaces and Wayland.
        // Sigh. Wayland is such a pile of steaming crap.
        // See https://github.com/kovidgoyal/kitty/issues/7174#issuecomment-2000033873
        // GL_FRAMEBUFFER_SRGB works anyway without this on Wayland.
        .srgb = !global_state.is_wayland,
        .allow_offline_renderers = true,
        .high_resolution = true,
        .swap_interval = default_swap_interval(),
    };
}

static void
native_surface_changed_callback(GLFWwindow *glfw_window) {
    for (size_t i = 0; i < global_state.num_os_windows; i++) {
        OSWindow *w = global_state.os_windows + i;
        if (w->handle == glfw_window) {
            if (w->gpu_surface) gpu_surface_native_changed(w->gpu_surface);
            break;
        }
    }
}
// }}}

void
get_platform_dependent_config_values(void *glfw_window) {
    if (OPT(click_interval) < 0) OPT(click_interval) = glfwGetDoubleClickInterval(glfw_window);
    if (OPT(cursor_blink_interval) < 0) {
        OPT(cursor_blink_interval) = ms_to_monotonic_t(500ll);
#ifdef __APPLE__
        monotonic_t cbi = cocoa_cursor_blink_interval();
        if (cbi >= 0) OPT(cursor_blink_interval) = cbi / 2;
#endif
    }
}

static const char *
appearance_name(GLFWColorScheme appearance) {
    const char *which = NULL;
    switch (appearance) {
        case GLFW_COLOR_SCHEME_NO_PREFERENCE: which = "no_preference"; break;
        case GLFW_COLOR_SCHEME_DARK: which = "dark"; break;
        case GLFW_COLOR_SCHEME_LIGHT: which = "light"; break;
    }
    return which;
}

static void
on_system_color_scheme_change(GLFWColorScheme appearance, bool is_initial_value) {
    const char *which = appearance_name(appearance);
    debug("system color-scheme changed to: %s is_initial_value: %d\n", which, is_initial_value);
    call_boss(on_system_color_scheme_change, "sO", which, is_initial_value ? Py_True : Py_False);
}

static void
on_clipboard_lost(GLFWClipboardType which) {
    call_boss(on_clipboard_lost, "s", which == GLFW_CLIPBOARD ? "clipboard" : "primary");
}

static bool
is_continuation_byte(unsigned char byte) {
    return (byte & 0xC0) == 0x80; // Continuation bytes have the form 10xxxxxx
}

static int
utf8_sequence_length(unsigned char byte) {
    if ((byte & 0x80) == 0) return 1;    // 0xxxxxxx: Single-byte ASCII
    if ((byte & 0xE0) == 0xC0) return 2; // 110xxxxx: Two-byte sequence
    if ((byte & 0xF0) == 0xE0) return 3; // 1110xxxx: Three-byte sequence
    if ((byte & 0xF8) == 0xF0) return 4; // 11110xxx: Four-byte sequence
    return -1;                           // Invalid first byte
}

// Function to remove invalid UTF-8 bytes from the end of a string
static void
remove_invalid_utf8_from_end(char *str, size_t len) {
    if (!len) return;
    // Start from the end of the string and move backward
    size_t i = len - 1;
    while (i > 0) {
        if (is_continuation_byte((unsigned char)str[i])) {
            // Continue backward to find the start of the potential UTF-8 sequence
            size_t start = i;
            while (start > 0 && is_continuation_byte((unsigned char)str[start])) start--;
            // Check if the sequence is valid
            int seq_len = utf8_sequence_length((unsigned char)str[start]);
            if (seq_len > 0 && start + seq_len == len) return; // Valid sequence found, stop trimming
            // Invalid sequence, trim it
            str[start] = '\0';
            len = start;
            i = start - 1;
        } else {
            // Not a continuation byte, check if it's a valid start byte
            int seq_len = utf8_sequence_length((unsigned char)str[i]);
            if (seq_len > 0 && i + seq_len == len) return; // Valid sequence found, stop trimming
            // Invalid byte, trim it
            str[i] = '\0';
            len = i;
            i--;
        }
    }
    // Handle the case where the entire string is invalid
    if (utf8_sequence_length((unsigned char)str[0]) < 0) str[0] = '\0';
}

static void
strip_csi_(const char *title, char *buf, size_t bufsz) {
    enum { NORMAL, IN_ESC, IN_CSI } state = NORMAL;
    char *dest = buf, *last = &buf[bufsz - 1];
    *dest = 0;
    *last = 0;

    for (; *title && dest < last; title++) {
        const unsigned char ch = *title;
        switch (state) {
            case NORMAL: {
                if (ch == 0x1b) {
                    state = IN_ESC;
                } else *(dest++) = ch;
            } break;
            case IN_ESC: {
                if (ch == '[') {
                    state = IN_CSI;
                } else {
                    if (ch >= ' ' && ch != DEL) *(dest++) = ch;
                    state = NORMAL;
                }
            } break;
            case IN_CSI: {
                if (!(('0' <= ch && ch <= '9') || ch == ';' || ch == ':')) {
                    if (ch > DEL) *(dest++) = ch; // UTF-8 multibyte
                    state = NORMAL;
                }
            } break;
        }
    }
    *dest = 0;
    remove_invalid_utf8_from_end(buf, dest - buf);
}


void
update_menu_bar_title(PyObject *title UNUSED) {
#ifdef __APPLE__
    static char buf[2048];
    strip_csi_(PyUnicode_AsUTF8(title), buf, arraysz(buf));
    RAII_PyObject(stitle, PyUnicode_FromString(buf));
    if (stitle) cocoa_update_menu_bar_title(stitle);
    else PyErr_Print();
#endif
}


void
request_tick_callback(void) {
    glfwPostEmptyEvent();
}

static void
min_size_for_os_window(OSWindow *window, int *min_width, int *min_height) {
    *min_width = MAX(8u, window->fonts_data->fcm.cell_width + 1);
    *min_height = MAX(8u, window->fonts_data->fcm.cell_height + 1);
}


static void get_window_dpi(GLFWwindow *w, double *x, double *y);
static void get_window_content_scale(GLFWwindow *w, float *xscale, float *yscale, double *xdpi, double *ydpi);

static bool
set_layer_shell_config_for(OSWindow *w, GLFWLayerShellConfig *lsc) {
    if (lsc) {
        lsc->related.background_opacity = effective_os_window_alpha(w);
        lsc->related.background_blur = OPT(background_blur);
        lsc->related.color_space = OPT(macos_colorspace);
        lsc->related.use_physical_screen_frame = OPT(macos_use_physical_screen_frame);
        if (OPT(macos_ns_window_layer)) snprintf(lsc->related.ns_window_layer, sizeof(lsc->related.ns_window_layer), "%s", OPT(macos_ns_window_layer));
        else lsc->related.ns_window_layer[0] = '\0';
        w->hide_on_focus_loss = lsc->hide_on_focus_loss;
    }
    return glfwSetLayerShellConfig(w->handle, lsc);
}

void
update_os_window_viewport(OSWindow *window, bool notify_boss) {
    int w, h, fw, fh;
    glfwGetFramebufferSize(window->handle, &fw, &fh);
    glfwGetWindowSize(window->handle, &w, &h);
    double xdpi = window->fonts_data->logical_dpi_x, ydpi = window->fonts_data->logical_dpi_y, new_xdpi, new_ydpi;
    float xscale, yscale;
    get_window_content_scale(window->handle, &xscale, &yscale, &new_xdpi, &new_ydpi);

    if (fw == window->viewport_width && fh == window->viewport_height && w == window->window_width && h == window->window_height && xdpi == new_xdpi &&
        ydpi == new_ydpi) {
        return; // no change, ignore
    }
    int min_width, min_height;
    min_size_for_os_window(window, &min_width, &min_height);
    window->viewport_resized_at = monotonic();
    if (w <= 0 || h <= 0 || fw < min_width || fh < min_height || (xscale >= 1 && fw < w) || (yscale >= 1 && fh < h)) {
        log_error("Invalid geometry ignored: framebuffer: %dx%d window: %dx%d scale: %f %f\n", fw, fh, w, h, xscale, yscale);
        if (!window->viewport_updated_at_least_once) {
            window->viewport_width = min_width;
            window->viewport_height = min_height;
            window->window_width = min_width;
            window->window_height = min_height;
            window->viewport_x_ratio = 1;
            window->viewport_y_ratio = 1;
            window->viewport_size_dirty = true;
            if (notify_boss) { call_boss(on_window_resize, "KiiO", window->id, window->viewport_width, window->viewport_height, Py_False); }
        }
        return;
    }
    window->viewport_updated_at_least_once = true;
    window->viewport_width = fw;
    window->viewport_height = fh;
    double xr = window->viewport_x_ratio, yr = window->viewport_y_ratio;
    window->viewport_x_ratio = (double)window->viewport_width / (double)w;
    window->viewport_y_ratio = (double)window->viewport_height / (double)h;
    bool dpi_changed =
        (xr != 0.0 && xr != window->viewport_x_ratio) || (yr != 0.0 && yr != window->viewport_y_ratio) || (xdpi != new_xdpi) || (ydpi != new_ydpi);

    window->viewport_size_dirty = true;
    window->viewport_width = MAX(window->viewport_width, min_width);
    window->viewport_height = MAX(window->viewport_height, min_height);
    window->window_width = MAX(w, min_width);
    window->window_height = MAX(h, min_height);
    if (!is_os_window_fullscreen(window)) {
        window->windowed_size.w = window->window_width;
        window->windowed_size.h = window->window_height;
    }
    if (notify_boss) { call_boss(on_window_resize, "KiiO", window->id, window->viewport_width, window->viewport_height, dpi_changed ? Py_True : Py_False); }
    if (dpi_changed && window->is_layer_shell && window->handle) set_layer_shell_config_for(window, NULL);
}

// callbacks {{{

void
update_os_window_references(void) {
    for (size_t i = 0; i < global_state.num_os_windows; i++) {
        OSWindow *w = global_state.os_windows + i;
        if (w->handle) glfwSetWindowUserPointer(w->handle, w);
    }
}

static OSWindow *
os_window_for_glfw_window(GLFWwindow *w) {
    OSWindow *ans = glfwGetWindowUserPointer(w);
    if (ans != NULL) return ans;
    for (size_t i = 0; i < global_state.num_os_windows; i++) {
        if ((GLFWwindow *)(global_state.os_windows[i].handle) == w) { return global_state.os_windows + i; }
    }
    return NULL;
}

static bool
set_callback_window(GLFWwindow *w) {
    global_state.callback_os_window = os_window_for_glfw_window(w);
    return global_state.callback_os_window != NULL;
}

static bool
is_window_ready_for_callbacks(void) {
    OSWindow *w = global_state.callback_os_window;
    if (w->num_tabs == 0) return false;
    Tab *t = w->tabs + w->active_tab;
    if (t->num_windows == 0) return false;
    return true;
}

#define WINDOW_CALLBACK(name, fmt, ...) call_boss(name, "K" fmt, global_state.callback_os_window->id, __VA_ARGS__)

static void
show_mouse_cursor(GLFWwindow *w) {
    glfwSetInputMode(w, GLFW_CURSOR, GLFW_CURSOR_NORMAL);
}

void
cursor_active_callback(monotonic_t now) {
    if (!global_state.callback_os_window) return;
    if (OPT(mouse_hide.unhide_wait) == 0) {
        show_mouse_cursor(global_state.callback_os_window->handle);
    } else if (OPT(mouse_hide.unhide_wait) > 0) {
        if (global_state.callback_os_window->mouse_activate_deadline == -1) {
            global_state.callback_os_window->mouse_activate_deadline = OPT(mouse_hide.unhide_wait) + now;
            global_state.callback_os_window->mouse_show_threshold =
                (int)(monotonic_t_to_s_double(OPT(mouse_hide.unhide_wait)) * OPT(mouse_hide.unhide_threshold));
        } else if (now < global_state.callback_os_window->mouse_activate_deadline) {
            if (global_state.callback_os_window->mouse_show_threshold > 0) { global_state.callback_os_window->mouse_show_threshold--; }
        } else {
            if (now < global_state.callback_os_window->mouse_activate_deadline + s_double_to_monotonic_t(0.5) &&
                global_state.callback_os_window->mouse_show_threshold == 0) {
                show_mouse_cursor(global_state.callback_os_window->handle);
            }
            global_state.callback_os_window->mouse_activate_deadline = -1;
        }
    }
}

// A window manager moves a window to make it fullscreen, possibly before marking
// it as fullscreen, so record the position only once it has stopped changing
#define WINDOWED_POSITION_SETTLE_TIME ms_to_monotonic_t(500ll)

static void
record_windowed_position(id_type timer_id UNUSED, void *d) {
    OSWindow *w = os_window_for_id((uintptr_t)d);
    if (!w || !w->handle) return;
    const monotonic_t wait = w->windowed_position.moved_at + WINDOWED_POSITION_SETTLE_TIME - monotonic();
    if (wait > 0) {
        add_main_loop_timer(wait, false, record_windowed_position, d, NULL);
        return;
    }
    w->windowed_position.check_scheduled = false;
    if (is_os_window_fullscreen(w)) return;
    glfwGetWindowPos(w->handle, &w->windowed_position.x, &w->windowed_position.y);
    w->windowed_position.is_set = true;
}

static void
schedule_windowed_position_check(OSWindow *w) {
    if (global_state.is_wayland || global_state.is_apple || w->is_layer_shell) return;
    w->windowed_position.moved_at = monotonic();
    if (w->windowed_position.check_scheduled) return;
    w->windowed_position.check_scheduled = true;
    add_main_loop_timer(WINDOWED_POSITION_SETTLE_TIME, false, record_windowed_position, (void *)(uintptr_t)w->id, NULL);
}

static void
window_pos_callback(GLFWwindow *window, int x UNUSED, int y UNUSED) {
    if (!set_callback_window(window)) return;
    schedule_windowed_position_check(global_state.callback_os_window);
#ifdef __APPLE__
    // Apple needs IME position to be accurate before the next key event
    OSWindow *osw = global_state.callback_os_window;
    if (osw->is_focused && is_window_ready_for_callbacks()) {
        Tab *tab = osw->tabs + osw->active_tab;
        Window *w = tab->windows + tab->active_window;
        if (w->render_data.screen) update_ime_position(w, w->render_data.screen);
    }
#endif
    global_state.callback_os_window = NULL;
}

static void
window_close_callback(GLFWwindow *window) {
    if (!set_callback_window(window)) return;
    global_state.callback_os_window->close_request = CONFIRMABLE_CLOSE_REQUESTED;
    global_state.has_pending_closes = true;
    request_tick_callback();
    glfwSetWindowShouldClose(window, false);
    global_state.callback_os_window = NULL;
}

static void
window_occlusion_callback(GLFWwindow *window, bool occluded) {
    if (!set_callback_window(window)) return;
    debug("OSWindow %llu occlusion state changed, occluded: %d\n", global_state.callback_os_window->id, occluded);
    if (!occluded) global_state.check_for_active_animated_images = true;
    update_os_window_visibility_reports(global_state.callback_os_window);
    request_tick_callback();
    global_state.callback_os_window = NULL;
}

static void
window_iconify_callback(GLFWwindow *window, int iconified) {
    if (!set_callback_window(window)) return;
    if (!iconified) global_state.check_for_active_animated_images = true;
    update_os_window_visibility_reports(global_state.callback_os_window);
    request_tick_callback();
    global_state.callback_os_window = NULL;
}

#ifdef __APPLE__
static void
cocoa_out_of_sequence_render(OSWindow *window) {
    make_os_window_context_current(window);
    window->needs_render = true;

    // On macOS Tahoe, the default framebuffer can become undefined during
    // screen change events. Try to recover by recreating the drawable.
    // See https://github.com/kovidgoyal/kitty/issues/9463
    if (!current_framebuffer_is_ok()) {
        debug_rendering("Cocoa OpenGL framebuffer broken, re-creating\n");
        if (!gpu_surface_recreate(window->gpu_surface) || !current_framebuffer_is_ok()) {
            debug_rendering("Cocoa OpenGL framebuffer re-creation failed\n");
            request_tick_callback();
            return;
        }
        // Recreation creates a new context, which does not have the per-context
        // objects and state, such as vertex arrays, framebuffers and uniform
        // buffer binding points, of the old one
        recreate_gpu_resources_for_os_window(window);
    }

    bool rendered = false;
    if (window->fonts_data->sprite_map) {
        window->needs_render = true;
        // The window must be drawn now, as the OS expects its contents to be
        // updated synchronously, for example, during a live resize, otherwise
        // it is blanked below. Ignore both render frames and render_interval.
        const OSWindowRef ref = os_window_ref(window);
        rendered = render_os_window(window, monotonic(), true, true);
        // Rendering calls into Python, which can add or remove OS Windows
        if (!(window = os_window_deref(ref))) return;
    }
    if (!rendered) {
        debug_rendering("Cocoa out of sequence render did not happen\n");
        blank_os_window(window);
        swap_window_buffers(window);
    }
    window->needs_render = true;
}

static void
cocoa_os_window_resized(GLFWwindow *w) {
    if (!set_callback_window(w)) return;
    if (global_state.callback_os_window->ignore_resize_events) return;
    cocoa_out_of_sequence_render(global_state.callback_os_window);
    global_state.callback_os_window = NULL;
}
#endif


// Apply a changed value of the render_interval option to an existing OS Window
void
apply_render_interval_to_os_window(OSWindow *w) {
    // The swap interval is zero during a live resize, it is restored when the resize ends
    if (!w->handle || !w->gpu_surface || w->live_resize.in_progress) return;
    gpu_surface_t orig_surface = make_os_window_context_current(w);
    apply_swap_interval(w->gpu_surface, -1);
    if (orig_surface) gpu_make_surface_current(orig_surface);
    w->needs_render = true;
}

void
change_live_resize_state(OSWindow *w, bool in_progress) {
    if (in_progress != w->live_resize.in_progress) {
        w->live_resize.in_progress = in_progress;
        w->live_resize.num_of_resize_events = 0;
        // During a live resize the window contents must be presented
        // immediately, without waiting for the next vertical blank
        gpu_surface_t orig_surface = make_os_window_context_current(w);
        apply_swap_interval(w->gpu_surface, in_progress ? 0 : -1);
#ifdef __APPLE__
        cocoa_out_of_sequence_render(w);
#endif
        if (orig_surface) gpu_make_surface_current(orig_surface);
    }
}

static void
live_resize_callback(GLFWwindow *w, bool started) {
    if (!set_callback_window(w)) return;
    if (global_state.callback_os_window->ignore_resize_events) return;
    global_state.callback_os_window->live_resize.from_os_notification = true;
    change_live_resize_state(global_state.callback_os_window, true);
    global_state.has_pending_resizes = true;
    if (!started) {
        global_state.callback_os_window->live_resize.os_says_resize_complete = true;
        request_tick_callback();
    }
    global_state.callback_os_window = NULL;
}

static void
framebuffer_size_callback(GLFWwindow *w, int width, int height) {
    if (!set_callback_window(w)) return;
    // The GPU surface must always match the size of the window framebuffer
    if (global_state.callback_os_window->gpu_surface && width > 0 && height > 0)
        gpu_surface_resize(global_state.callback_os_window->gpu_surface, (uint32_t)width, (uint32_t)height);
    if (global_state.callback_os_window->ignore_resize_events) return;
    int min_width, min_height;
    min_size_for_os_window(global_state.callback_os_window, &min_width, &min_height);
    if (width >= min_width && height >= min_height) {
        OSWindow *window = global_state.callback_os_window;
        global_state.has_pending_resizes = true;
        change_live_resize_state(global_state.callback_os_window, true);
        window->live_resize.last_resize_event_at = monotonic();
        window->live_resize.width = MAX(0, width);
        window->live_resize.height = MAX(0, height);
        window->live_resize.num_of_resize_events++;
        make_os_window_context_current(window);
        set_gpu_viewport(width, height);
        request_tick_callback();
    } else log_error("Ignoring resize request for tiny size: %dx%d", width, height);
    global_state.callback_os_window = NULL;
}

static void
dpi_change_callback(GLFWwindow *w, float x_scale UNUSED, float y_scale UNUSED) {
    if (!set_callback_window(w)) return;
    if (global_state.callback_os_window->ignore_resize_events) return;
    // Ensure update_os_window_viewport() is called in the near future, it will
    // take care of DPI changes.
    OSWindow *window = global_state.callback_os_window;
    change_live_resize_state(global_state.callback_os_window, true);
    global_state.has_pending_resizes = true;
    window->live_resize.last_resize_event_at = monotonic();
    global_state.callback_os_window = NULL;
    request_tick_callback();
}

static void
refresh_callback(GLFWwindow *w) {
    if (!set_callback_window(w)) return;
    if (!global_state.callback_os_window->redraw_count) global_state.callback_os_window->redraw_count++;
    global_state.callback_os_window = NULL;
    request_tick_callback();
}

static int
key_to_modifier(uint32_t key, bool *is_left) {
    *is_left = false;
    switch (key) {
        case GLFW_FKEY_LEFT_SHIFT: *is_left = true; /* fallthrough */
        case GLFW_FKEY_RIGHT_SHIFT: return GLFW_MOD_SHIFT;
        case GLFW_FKEY_LEFT_CONTROL: *is_left = true; /* fallthrough */
        case GLFW_FKEY_RIGHT_CONTROL: return GLFW_MOD_CONTROL;
        case GLFW_FKEY_LEFT_ALT: *is_left = true; /* fallthrough */
        case GLFW_FKEY_RIGHT_ALT: return GLFW_MOD_ALT;
        case GLFW_FKEY_LEFT_SUPER: *is_left = true; /* fallthrough */
        case GLFW_FKEY_RIGHT_SUPER: return GLFW_MOD_SUPER;
        case GLFW_FKEY_LEFT_HYPER: *is_left = true; /* fallthrough */
        case GLFW_FKEY_RIGHT_HYPER: return GLFW_MOD_HYPER;
        case GLFW_FKEY_LEFT_META: *is_left = true; /* fallthrough */
        case GLFW_FKEY_RIGHT_META: return GLFW_MOD_META;
        default: return -1;
    }
}

// The inverse of key_to_modifier(), used to keep a modifier key's own identity
// consistent with its remapped modifier bit.
static uint32_t
modifier_to_key(int modifier, bool is_left) {
    switch (modifier) {
        case GLFW_MOD_SHIFT: return is_left ? GLFW_FKEY_LEFT_SHIFT : GLFW_FKEY_RIGHT_SHIFT;
        case GLFW_MOD_CONTROL: return is_left ? GLFW_FKEY_LEFT_CONTROL : GLFW_FKEY_RIGHT_CONTROL;
        case GLFW_MOD_ALT: return is_left ? GLFW_FKEY_LEFT_ALT : GLFW_FKEY_RIGHT_ALT;
        case GLFW_MOD_SUPER: return is_left ? GLFW_FKEY_LEFT_SUPER : GLFW_FKEY_RIGHT_SUPER;
        case GLFW_MOD_HYPER: return is_left ? GLFW_FKEY_LEFT_HYPER : GLFW_FKEY_RIGHT_HYPER;
        case GLFW_MOD_META: return is_left ? GLFW_FKEY_LEFT_META : GLFW_FKEY_RIGHT_META;
        default: return 0;
    }
}

static_assert(
    GLFW_MOD_LAST < (1 << arraysz(((Options *)NULL)->modifier_remap)),
    "Options.modifier_remap is indexed by modifier bit position, it must cover every GLFW modifier");

#ifdef __APPLE__
// Map a modifier named in kitty.conf back to the physical modifier that now
// produces it (for the macOS menu bar). Unlike apply_modifier_remap() this is not
// always possible, so it reports failure rather than guessing: false when more
// than one source maps onto these modifiers, or when a requested modifier has
// been remapped away so nothing physical produces it any more.
static bool
invert_modifier_remap(int mods, int *ans) {
    if (!OPT(modifier_remap_mask)) {
        *ans = mods;
        return true;
    }
    int consumed = 0, produced = 0;
    for (unsigned i = 0; i < arraysz(OPT(modifier_remap)); i++) {
        const int dest = OPT(modifier_remap)[i];
        if (!dest || (mods & dest) != dest) continue;
        if (consumed & dest) return false;
        consumed |= dest;
        produced |= 1 << i;
    }
    const int leftover = mods & ~consumed;
    if (leftover & OPT(modifier_remap_mask)) return false;
    *ans = leftover | produced;
    return true;
}
#endif

#ifndef __APPLE__
typedef struct modifier_key_state {
    bool left, right;
} modifier_key_state;

static void
update_modifier_state_on_modifier_key_event(GLFWkeyevent *ev, int key_modifier, bool is_left) {
    // Update mods state to be what the kitty keyboard protocol requires, as on Linux modifier key events do not update modifier bits
    static modifier_key_state all_states[8] = {0};
    modifier_key_state *state = all_states + MIN((unsigned)__builtin_ctz(key_modifier), sizeof(all_states) - 1);
    const int modifier_was_set_before_event = ev->mods & key_modifier;
    const bool is_release = ev->action == GLFW_RELEASE;
    if (modifier_was_set_before_event) {
        // a press with modifier already set means other modifier key is pressed
        if (!is_release) {
            if (is_left) state->right = true;
            else state->left = true;
        }
    } else {
        // if modifier is not set before event, means both keys are released
        state->left = false;
        state->right = false;
    }
    if (is_release) {
        if (is_left) state->left = false;
        else state->right = false;
        if (modifier_was_set_before_event && !state->left && !state->right) ev->mods &= ~key_modifier;
    } else {
        if (is_left) state->left = true;
        else state->right = true;
        ev->mods |= key_modifier;
    }
}
#endif

static void
key_callback(GLFWwindow *w, GLFWkeyevent *ev) {
    if (!set_callback_window(w)) return;
#ifdef __APPLE__
    cocoa_clear_dock_badge_if_set();
#endif
    bool is_left;
    int key_modifier = key_to_modifier(ev->key, &is_left);
    // remap_modifier is applied to the modifier bits inside glfw, before the
    // platform produces the keysym and text. What is left to do here is a
    // modifier key's own identity, so that a program reading the keyboard
    // protocol does not see a self-contradictory event such as ctrl+LEFT_HYPER.
    //
    // This has to happen BEFORE the state fixup below, and key_modifier has to
    // become the remapped modifier: the event's mods already carry the remapped
    // bit, so adding the physical one there would report the physical modifier
    // on press and the remapped one on release.
    if (key_modifier > 0 && (OPT(modifier_remap_mask) & key_modifier)) {
        const int dest = OPT(modifier_remap)[__builtin_ctz((unsigned)key_modifier)];
        if (dest && !(dest & (dest - 1))) { // only when the destination is a single modifier
            const uint32_t remapped_key = modifier_to_key(dest, is_left);
            if (remapped_key) {
                debug_input("\x1b[35mremap_modifier\x1b[m: modifier key 0x%x -> 0x%x\n", ev->key, remapped_key);
                ev->key = remapped_key;
                key_modifier = dest;
            }
        }
    }
#ifndef __APPLE__
    if (key_modifier != -1) update_modifier_state_on_modifier_key_event(ev, key_modifier, is_left);
#endif
    const int old_mods = global_state.mods_at_last_key_or_button_event;
    global_state.mods_at_last_key_or_button_event = ev->mods;
    global_state.callback_os_window->cursor_blink_zero_time = monotonic();
    global_state.callback_os_window->user_is_idle = false;
    global_state.callback_os_window->shader_anim_event_registry |= (1u << SHADER_ANIM_EVENT_USER_ACTIVITY);
    if (is_window_ready_for_callbacks()) {
        update_link_hover_for_modifiers(old_mods, ev->mods);
        if (!ev->fake_event_on_focus_change) on_key_input(ev);
    }
    global_state.callback_os_window = NULL;
    request_tick_callback();
}

// Sets the mouse position from window co-ordinates, converting to viewport
// pixels and then to where custom shaders actually show the content under it
void
set_os_window_mouse_position(OSWindow *window, double x, double y) {
    window->mouse_x = x * window->viewport_x_ratio;
    window->mouse_y = y * window->viewport_y_ratio;
    map_pointer_position(window, &window->mouse_x, &window->mouse_y);
}

static void
cursor_enter_callback(GLFWwindow *w, int entered) {
    if (!set_callback_window(w)) return;
    double x, y;
    glfwGetCursorPos(w, &x, &y);
    monotonic_t now = monotonic();
    global_state.callback_os_window->last_mouse_activity_at = now;
    const double old_mouse_x = global_state.callback_os_window->mouse_x, old_mouse_y = global_state.callback_os_window->mouse_y;
    set_os_window_mouse_position(global_state.callback_os_window, x, y);
    // focus_follows_mouse should react to the mouse moving, not to a window
    // appearing under a stationary cursor (such as when returning to this
    // desktop/space). Detect genuine motion by comparing against the last
    // known cursor position so an enter caused by mouse motion still switches
    // focus, while a stationary reappearance does not.
    bool cursor_moved = old_mouse_x != global_state.callback_os_window->mouse_x || old_mouse_y != global_state.callback_os_window->mouse_y;
    if (entered) {
        debug_input("Mouse cursor entered window: %llu at %fx%f\n", global_state.callback_os_window->id, x, y);
        cursor_active_callback(now);
        if (is_window_ready_for_callbacks()) enter_event(global_state.mods_at_last_key_or_button_event, cursor_moved);
    } else {
        debug_input("Mouse cursor left window: %llu\n", global_state.callback_os_window->id);
        if (is_window_ready_for_callbacks()) leave_event(global_state.mods_at_last_key_or_button_event);
    }
    request_tick_callback();
    global_state.callback_os_window = NULL;
}

static bool
refresh_mouse_position_for_hit_test(GLFWwindow *w, OSWindow *window) {
#ifdef __APPLE__
    if (__builtin_available(macOS 26.0, *)) {
        // AppKit can report stale mouseMoved locations after application focus changes.
        // Query the current position for discrete pointer events without emitting a move event.
        double x, y;
        glfwGetCursorPos(w, &x, &y);
        set_os_window_mouse_position(window, x, y);
        return true;
    }
#else
    (void)w;
    (void)window;
#endif
    return false;
}

static void
dispatch_mouse_button(OSWindow *window, int button, int action, int mods, monotonic_t timestamp) {
    window->mouse_button_pressed[button] = action == GLFW_PRESS;
    if (button == GLFW_MOUSE_BUTTON_LEFT && action == GLFW_PRESS) {
        window->mouse_left_press_x = window->mouse_x;
        window->mouse_left_press_y = window->mouse_y;
    }
    if (is_window_ready_for_callbacks()) mouse_event(button, mods, action, timestamp);
}

static void
mouse_button_callback(GLFWwindow *w, int button, int action, int mods, monotonic_t timestamp) {
    if (!set_callback_window(w)) return;
#ifdef __APPLE__
    cocoa_clear_dock_badge_if_set();
#endif
    monotonic_t now = monotonic();
    cursor_active_callback(now);
    global_state.mods_at_last_key_or_button_event = mods;
    OSWindow *window = global_state.callback_os_window;
    window->last_mouse_activity_at = now;
    if (button >= 0 && (unsigned int)button < arraysz(global_state.callback_os_window->mouse_button_pressed)) {
        bool position_was_refreshed = refresh_mouse_position_for_hit_test(w, window);
        if (!window->has_received_cursor_pos_event) { // ensure mouse position is correct
            window->has_received_cursor_pos_event = true;
            if (!position_was_refreshed) {
                double x, y;
                glfwGetCursorPos(w, &x, &y);
                set_os_window_mouse_position(window, x, y);
            }
            if (is_window_ready_for_callbacks()) mouse_event(-1, mods, -1, timestamp);
        }
        dispatch_mouse_button(window, button, action, mods, timestamp);
    }
    request_tick_callback();
    global_state.callback_os_window = NULL;
}

static void
on_mouse_position_update(double x, double y, monotonic_t timestamp) {
    monotonic_t now = monotonic();
    cursor_active_callback(now);
    global_state.callback_os_window->last_mouse_activity_at = now;
    global_state.callback_os_window->cursor_blink_zero_time = now;
    global_state.callback_os_window->user_is_idle = false;
    global_state.callback_os_window->shader_anim_event_registry |= (1u << SHADER_ANIM_EVENT_USER_ACTIVITY);
    set_os_window_mouse_position(global_state.callback_os_window, x, y);
    global_state.callback_os_window->has_received_cursor_pos_event = true;
    if (is_window_ready_for_callbacks()) mouse_event(-1, global_state.mods_at_last_key_or_button_event, -1, timestamp);
    request_tick_callback();
}

static void
cursor_pos_callback(GLFWwindow *w, double x, double y, monotonic_t timestamp) {
    if (!set_callback_window(w)) return;
    on_mouse_position_update(x, y, timestamp);
    global_state.callback_os_window = NULL;
}

static void
scroll_callback(GLFWwindow *w, const GLFWScrollEvent *ev) {
    if (!set_callback_window(w)) return;
    if (global_state.callback_os_window->is_focused) refresh_mouse_position_for_hit_test(w, global_state.callback_os_window);
    monotonic_t now = monotonic();
    if (OPT(mouse_hide.scroll_unhide)) cursor_active_callback(now);
    global_state.callback_os_window->last_mouse_activity_at = now;
    if (is_window_ready_for_callbacks()) scroll_event(ev);
    request_tick_callback();
    global_state.callback_os_window = NULL;
}

static int
tablet_mouse_button(GLFWTabletButton button) {
    switch (button) {
        case GLFW_TABLET_TIP: return GLFW_MOUSE_BUTTON_LEFT;
        case GLFW_TABLET_STYLUS: return GLFW_MOUSE_BUTTON_MIDDLE;
        case GLFW_TABLET_STYLUS2: return GLFW_MOUSE_BUTTON_RIGHT;
        case GLFW_TABLET_STYLUS3: return GLFW_MOUSE_BUTTON_4;
    }
    return -1;
}

void
on_tablet_input(const GLFWTabletEvent *ev) {
    OSWindow *osw = global_state.callback_os_window;
    const OSWindowRef ref = os_window_ref(osw);
    const int mods = ev->keyboard_modifiers;
    const bool leaving = ev->left || ev->canceled;
    if (OPT(debug_keyboard)) {
        timed_debug_print(
            "Tablet tool=%u type=%d%s%s%s position=%.2f,%.2f pressure=%.4f tilt=%.2f,%.2f modifiers=%s\n",
            ev->tool_id,
            ev->type,
            ev->entered ? " enter" : "",
            ev->left ? " leave" : "",
            ev->canceled ? " cancel" : "",
            ev->x,
            ev->y,
            ev->pressure,
            ev->tilt_x,
            ev->tilt_y,
            format_mods(mods));
        for (size_t i = 0; i < ev->num_buttons; i++)
            timed_debug_print("Tablet tool=%u button=%d %s\n", ev->tool_id, ev->buttons[i].button, ev->buttons[i].action == GLFW_PRESS ? "press" : "release");
    }
    if (ev->type != GLFW_TABLET_PEN && ev->type != GLFW_TABLET_ERASER) return;
    if (osw->tablet.buttons && osw->tablet.tool_id != ev->tool_id) return;
    if (!osw->tablet.buttons) {
        for (int b = 0; b <= GLFW_MOUSE_BUTTON_LAST; b++)
            if (osw->mouse_button_pressed[b]) return;
    }
    if (ev->has_position && !ev->canceled && (ev->moved || ev->num_buttons)) {
        osw->tablet.tool_id = ev->tool_id;
        global_state.mods_at_last_key_or_button_event = mods;
        const double old_x = osw->mouse_x, old_y = osw->mouse_y;
        set_os_window_mouse_position(osw, ev->x, ev->y);
        // some compositors also send the same motion through wl_pointer
        const bool moved = ev->entered || !osw->has_received_cursor_pos_event || osw->mouse_x != old_x || osw->mouse_y != old_y;
        osw->has_received_cursor_pos_event = true;
        osw->cursor_blink_zero_time = osw->last_mouse_activity_at = monotonic();
        osw->user_is_idle = false;
        osw->shader_anim_event_registry |= (1u << SHADER_ANIM_EVENT_USER_ACTIVITY);
        if (moved && is_window_ready_for_callbacks()) mouse_event(-1, mods, -1, ev->timestamp);
        for (size_t i = 0; i < ev->num_buttons; i++) {
            // dispatch can run python and move or remove the window
            global_state.callback_os_window = osw = os_window_deref(ref);
            if (!osw) return;
            const GLFWTabletButtonEvent *change = ev->buttons + i;
            const int button = tablet_mouse_button(change->button);
            if (button < 0) continue;
            const unsigned bit = 1u << button;
            if (change->action == GLFW_PRESS) {
                if (osw->mouse_button_pressed[button]) continue;
                osw->tablet.buttons |= bit;
            } else {
                if (!(osw->tablet.buttons & bit)) continue;
                osw->tablet.buttons &= ~bit;
            }
            dispatch_mouse_button(osw, button, change->action, mods, ev->timestamp);
        }
    }
    if (!leaving) return;
    global_state.callback_os_window = osw = os_window_deref(ref);
    if (!osw || osw->tablet.tool_id != ev->tool_id) return;
    for (int button = 0; osw->tablet.buttons && button <= GLFW_MOUSE_BUTTON_LAST; button++) {
        if (!(osw->tablet.buttons & (1u << button))) continue;
        osw->tablet.buttons &= ~(1u << button);
        dispatch_mouse_button(osw, button, GLFW_RELEASE, mods, ev->timestamp);
        global_state.callback_os_window = osw = os_window_deref(ref);
        if (!osw) return;
    }
    osw->tablet.tool_id = 0;
    if (is_window_ready_for_callbacks()) leave_event(mods);
}

static void
tablet_callback(GLFWwindow *w, const GLFWTabletEvent *ev) {
    if (!set_callback_window(w)) return;
    on_tablet_input(ev);
    request_tick_callback();
    global_state.callback_os_window = NULL;
}

// Touch {{{
// A touchscreen is turned into mouse and scroll events. Only the first finger of a
// sequence counts, the others are ignored. A finger that stays within
// TOUCH_TAP_SLOP is a left click where it landed, sent when it lifts. A finger that
// moves at once scrolls, through the momentum scroller, so the content follows it
// and coasts once it lifts, as with a touchpad. A finger held still for
// TOUCH_SELECT_HOLD before it moves drags the left button from where it landed,
// which selects text as a mouse drag does.
#define TOUCH_TAP_SLOP 8.0
#define TOUCH_SELECT_HOLD ms_to_monotonic_t(400ll)

typedef enum TouchGestureState { TOUCH_IDLE, TOUCH_PENDING, TOUCH_SCROLLING, TOUCH_SELECTING, TOUCH_IGNORED } TouchGestureState;

static struct {
    TouchGestureState state;
    id_type os_window_id;
    int32_t point_id;
    double start_x, start_y, last_x, last_y;
    monotonic_t down_at;
} touch_gesture = {0};

static const char *
touch_event_type_name(GLFWTouchEventType t) {
    switch (t) {
        case GLFW_TOUCH_BEGIN: return "begin";
        case GLFW_TOUCH_UPDATE: return "update";
        case GLFW_TOUCH_END: return "end";
        case GLFW_TOUCH_CANCEL: return "cancel";
    }
    return "unknown";
}

static const char *
touch_point_state_name(GLFWTouchPointState t) {
    switch (t) {
        case GLFW_TOUCH_POINT_PRESSED: return "pressed";
        case GLFW_TOUCH_POINT_MOVED: return "moved";
        case GLFW_TOUCH_POINT_STATIONARY: return "stationary";
        case GLFW_TOUCH_POINT_RELEASED: return "released";
    }
    return "unknown";
}

// Moves the mouse position kitty uses to the finger and reports the move, without
// showing the mouse cursor, which is not where the finger is
// The OS window of the current touch gesture. It is looked up afresh for every
// mouse event synthesized from a touch, as dispatching those events can run Python
// code that creates OS windows, re-allocating the array of OS windows.
static OSWindow *
touch_os_window(void) {
    OSWindow *osw = os_window_for_id(touch_gesture.os_window_id);
    global_state.callback_os_window = osw;
    return osw;
}

static void
touch_move_mouse(double x, double y, int mods) {
    OSWindow *osw = touch_os_window();
    if (!osw) return;
    const monotonic_t now = monotonic();
    osw->last_mouse_activity_at = now;
    osw->cursor_blink_zero_time = now;
    osw->user_is_idle = false;
    osw->shader_anim_event_registry |= (1u << SHADER_ANIM_EVENT_USER_ACTIVITY);
    set_os_window_mouse_position(osw, x, y);
    osw->has_received_cursor_pos_event = true;
    if (is_window_ready_for_callbacks()) mouse_event(-1, mods, -1, 0);
}

static void
touch_press_left_button(int action, int mods) {
    OSWindow *osw = touch_os_window();
    if (!osw) return;
    global_state.mods_at_last_key_or_button_event = mods;
    dispatch_mouse_button(osw, GLFW_MOUSE_BUTTON_LEFT, action, mods, 0);
}

// The momentum scroller delivers its scroll events through scroll_callback() at
// once, which clears global_state.callback_os_window, so it is restored afterwards
static void
touch_scroll(GLFWwindow *w, double dx, double dy, bool stopped, int mods, monotonic_t timestamp) {
    if (!glfwFeedMomentumScroller) return;
    glfwFeedMomentumScroller(w, dx, dy, mods, stopped, timestamp);
    touch_os_window();
}

static void
touch_gesture_reset(void) {
    zero_at_ptr(&touch_gesture);
}

static void
touch_gesture_cancel(int mods) {
    switch (touch_gesture.state) {
        case TOUCH_SELECTING:
            // The button is let go, so that it is not left held down
            touch_press_left_button(GLFW_RELEASE, mods);
            break;
        case TOUCH_SCROLLING:
            if (glfwCancelMomentumScroll) glfwCancelMomentumScroll();
            break;
        case TOUCH_IDLE:
        case TOUCH_PENDING:
        case TOUCH_IGNORED: break;
    }
    touch_gesture_reset();
}

static void
touch_gesture_moved(GLFWwindow *w, const GLFWTouchPoint *p, int mods, monotonic_t timestamp) {
    switch (touch_gesture.state) {
        case TOUCH_PENDING:
            if (fabs(p->x - touch_gesture.start_x) <= TOUCH_TAP_SLOP && fabs(p->y - touch_gesture.start_y) <= TOUCH_TAP_SLOP) return;
            if (timestamp - touch_gesture.down_at >= TOUCH_SELECT_HOLD) {
                touch_gesture.state = TOUCH_SELECTING;
                touch_move_mouse(touch_gesture.start_x, touch_gesture.start_y, mods);
                touch_press_left_button(GLFW_PRESS, mods);
                touch_move_mouse(p->x, p->y, mods);
            } else {
                touch_gesture.state = TOUCH_SCROLLING;
                // Scroll events go to the kitty window under the mouse position, and
                // are reported at it to programs that track the mouse
                touch_move_mouse(touch_gesture.start_x, touch_gesture.start_y, mods);
                touch_scroll(w, p->x - touch_gesture.start_x, p->y - touch_gesture.start_y, false, mods, timestamp);
            }
            break;
        case TOUCH_SELECTING: touch_move_mouse(p->x, p->y, mods); break;
        case TOUCH_SCROLLING: touch_scroll(w, p->x - touch_gesture.last_x, p->y - touch_gesture.last_y, false, mods, timestamp); break;
        case TOUCH_IDLE:
        case TOUCH_IGNORED: break;
    }
    touch_gesture.last_x = p->x;
    touch_gesture.last_y = p->y;
}

static void
touch_gesture_released(GLFWwindow *w, int mods, monotonic_t timestamp) {
    switch (touch_gesture.state) {
        case TOUCH_PENDING:
            touch_move_mouse(touch_gesture.start_x, touch_gesture.start_y, mods);
            touch_press_left_button(GLFW_PRESS, mods);
            touch_press_left_button(GLFW_RELEASE, mods);
            break;
        case TOUCH_SELECTING: touch_press_left_button(GLFW_RELEASE, mods); break;
        case TOUCH_SCROLLING: touch_scroll(w, 0, 0, true, mods, timestamp); break;
        case TOUCH_IDLE:
        case TOUCH_IGNORED: break;
    }
    touch_gesture_reset();
}

static void
touch_callback(GLFWwindow *w, const GLFWTouchEvent *ev) {
    if (!set_callback_window(w)) return;
    OSWindow *osw = global_state.callback_os_window;
    if (OPT(debug_keyboard)) {
        char points[1024];
        size_t pos = 0;
        points[0] = 0;
        for (size_t i = 0; i < ev->num_points && pos < sizeof(points); i++) {
            const GLFWTouchPoint *p = ev->points + i;
            const int n = snprintf(points + pos, sizeof(points) - pos, " [%d %s %.1f,%.1f]", p->id, touch_point_state_name(p->state), p->x, p->y);
            if (n < 0) break;
            pos += (size_t)n;
        }
        timed_debug_print("\x1b[33mTouch\x1b[m %s modifiers: %s%s\n", touch_event_type_name(ev->type), format_mods(ev->keyboard_modifiers), points);
    }
    const int mods = ev->keyboard_modifiers;
    // The OS window of a gesture can close before its fingers lift, and then it
    // gets no more events
    if (touch_gesture.state != TOUCH_IDLE && !os_window_for_id(touch_gesture.os_window_id)) touch_gesture_reset();
    if (touch_gesture.state != TOUCH_IDLE && touch_gesture.os_window_id != osw->id) {
        // A finger on another OS window: only the first finger of a sequence counts
        global_state.callback_os_window = NULL;
        return;
    }
    if (ev->type == GLFW_TOUCH_CANCEL) {
        touch_gesture_cancel(mods);
        request_tick_callback();
        global_state.callback_os_window = NULL;
        return;
    }
    if (ev->type == GLFW_TOUCH_BEGIN) {
        touch_gesture_cancel(mods);
        touch_gesture.os_window_id = osw->id;
        if (ev->num_points == 1) {
            const GLFWTouchPoint *p = ev->points;
            touch_gesture.state = TOUCH_PENDING;
            touch_gesture.point_id = p->id;
            touch_gesture.start_x = touch_gesture.last_x = p->x;
            touch_gesture.start_y = touch_gesture.last_y = p->y;
            touch_gesture.down_at = ev->timestamp;
        } else touch_gesture.state = TOUCH_IGNORED; // several fingers at once are not handled
    }
    for (size_t i = 0; i < ev->num_points && touch_gesture.state != TOUCH_IDLE; i++) {
        const GLFWTouchPoint *p = ev->points + i;
        if (p->id != touch_gesture.point_id) {
            // A second finger before the first was recognised makes a gesture
            // that is not handled
            if (p->state == GLFW_TOUCH_POINT_PRESSED && touch_gesture.state == TOUCH_PENDING) touch_gesture.state = TOUCH_IGNORED;
            continue;
        }
        switch (p->state) {
            case GLFW_TOUCH_POINT_MOVED: touch_gesture_moved(w, p, mods, ev->timestamp); break;
            case GLFW_TOUCH_POINT_RELEASED: touch_gesture_released(w, mods, ev->timestamp); break;
            case GLFW_TOUCH_POINT_PRESSED:
            case GLFW_TOUCH_POINT_STATIONARY: break;
        }
    }
    // The sequence is over once every finger has lifted
    if (ev->type == GLFW_TOUCH_END) touch_gesture_reset();
    request_tick_callback();
    global_state.callback_os_window = NULL;
}
// }}}

static id_type focus_counter = 0;

static void
set_os_window_visibility(OSWindow *w, int set_visible, bool move_to_active_screen) {
    if (set_visible) {
        glfwShowWindow(w->handle, move_to_active_screen);
        w->needs_render = true;
        w->render_state = RENDER_FRAME_NOT_REQUESTED;
        w->keep_rendering_till_swap = 256; // try this many times
        request_tick_callback();
    } else glfwHideWindow(w->handle);
    update_os_window_visibility_reports(w);
}

static void
update_os_window_visibility_based_on_focus(id_type timer_id UNUSED, void *d) {
    OSWindow *osw = os_window_for_id((uintptr_t)d);
    if (osw && osw->hide_on_focus_loss && !osw->is_focused) set_os_window_visibility(osw, 0, false);
}

static void
cancel_os_window_bell_attention(OSWindow *w) {
    if (w && w->handle && w->bell_attention_requested) {
        w->bell_attention_requested = false;
        glfwCancelWindowAttention(w->handle);
    }
}

static void window_focus_callback(GLFWwindow *w, int focused);

static void
unfocus_stale_os_windows(GLFWwindow *focused_window) {
    // On macOS, new windows are assumed to be focused when created, as macOS
    // does not send the focus in event until the window is shown. If the
    // window never actually becomes key, for instance, because it was created
    // with --keep-focus and focus went back to another window, it never gets
    // a focus out event and remains focused. Since only one window can be key,
    // when a window gets focus, any other window that is still marked focused
    // but is not actually key is stale, so send it a focus out.
    id_type stale[16];
    size_t num_stale = 0;
    for (size_t i = 0; i < global_state.num_os_windows && num_stale < arraysz(stale); i++) {
        OSWindow *q = global_state.os_windows + i;
        if (q->handle && q->handle != focused_window && q->is_focused && !glfwGetWindowAttrib(q->handle, GLFW_FOCUSED)) stale[num_stale++] = q->id;
    }
    // Look the windows up again each time, as the callback calls into Python,
    // which can close OS windows
    for (size_t i = 0; i < num_stale; i++) {
        OSWindow *q = os_window_for_id(stale[i]);
        if (q && q->handle && q->is_focused) {
            debug_input("Unfocusing OS window 0x%llu as it is not actually focused\n", q->id);
            window_focus_callback(q->handle, 0);
        }
    }
}

static void
window_focus_callback(GLFWwindow *w, int focused) {
    if (focused && global_state.is_apple) unfocus_stale_os_windows(w);
    if (!set_callback_window(w)) return;
#define osw global_state.callback_os_window
    debug_input("\x1b[35mon_focus_change\x1b[m: window id: 0x%llu focused: %d\n", osw->id, focused);
    bool focus_changed = osw->is_focused != focused;
    osw->is_focused = focused ? true : false;
    if (focus_changed) record_os_window_focus_change_for_shaders(osw, focused);
    monotonic_t now = monotonic();
    id_type wid = osw->id;
    if (focused) {
        cancel_os_window_bell_attention(osw);
        cursor_active_callback(now);
        focus_in_event();
        osw->last_focused_counter = ++focus_counter;
        global_state.check_for_active_animated_images = true;
    }
    osw->last_mouse_activity_at = now;
    osw->cursor_blink_zero_time = now;
    if (is_window_ready_for_callbacks()) {
        GLFWIMEUpdateEvent ev = {.type = GLFW_IME_UPDATE_FOCUS, .focused = focused};
        // On focus loss update the IME before reporting the focus change, so
        // that any pre-edit text the IME commits reaches the child before the
        // focus out event. Updating the IME can dispatch key events which reset
        // callback_os_window, so look it up again.
        if (!focused) {
            glfwUpdateIMEState(osw->handle, &ev);
            osw = os_window_for_id(wid);
        }
        if (osw) {
            WINDOW_CALLBACK(on_focus, "O", focused ? Py_True : Py_False);
            if (!osw || osw->id != wid) osw = os_window_for_id(wid);
        }
        if (osw && focused) {
            glfwUpdateIMEState(osw->handle, &ev);
            if ((osw = os_window_for_id(wid))) {
                Tab *tab = osw->tabs + osw->active_tab;
                Window *window = tab->windows + tab->active_window;
                if (window->render_data.screen) update_ime_position(window, window->render_data.screen);
            }
        }
    }
    request_tick_callback();
    if (osw && osw->handle && !focused && focus_changed && osw->hide_on_focus_loss && glfwGetWindowAttrib(osw->handle, GLFW_VISIBLE)) {
        add_main_loop_timer(0, false, update_os_window_visibility_based_on_focus, (void *)(uintptr_t)osw->id, NULL);
    }
    osw = NULL;
#undef osw
}

#define TAB_DRAG_MIME_NUMBER 400
#define WINDOW_DRAG_MIME_NUMBER 401

static int
is_droppable_mime(const char *mime) {
    static char tab_mime[64] = {0};
    if (!tab_mime[0]) snprintf(tab_mime, sizeof(tab_mime), "application/net.kovidgoyal.kitty-tab-%d", getpid());
    if (strcmp(mime, tab_mime) == 0) return TAB_DRAG_MIME_NUMBER;
    static char window_mime[64] = {0};
    if (!window_mime[0]) snprintf(window_mime, sizeof(window_mime), "application/net.kovidgoyal.kitty-window-%d", getpid());
    if (strcmp(mime, window_mime) == 0) return WINDOW_DRAG_MIME_NUMBER;
    if (strcmp(mime, "text/uri-list") == 0) return 3;
    if (strcmp(mime, "text/plain;charset=utf-8") == 0) return 2;
    if (strcmp(mime, "text/plain") == 0) return 1;
    return 0;
}

static size_t
remove_duplicate_mimes(const char **mimes, size_t count) {
    // Use simple O(n²) scan since lists are typically small
    size_t new_count = 0;
    for (size_t i = 0; i < count; i++) {
        bool is_duplicate = false;
        for (size_t j = 0; j < new_count; j++) {
            if (strcmp(mimes[i], mimes[j]) == 0) {
                is_duplicate = true;
                break;
            }
        }
        if (!is_duplicate) {
            if (new_count != i) SWAP(mimes[i], mimes[new_count]);
            new_count++;
        }
    }
    return new_count;
}

static void
update_allowed_mimes_for_drop(GLFWDropEvent *ev) {
    if (ev->mimes && ev->num_mimes) {
        // Sort MIME types by priority (descending) and keep only accepted ones
        // Use simple bubble sort since lists are typically small
        size_t new_count = 0;
        // Use stack-allocated array for priorities (count is typically small)
        int priorities[32];
        int *prio_arr = (ev->num_mimes <= (int)arraysz(priorities)) ? priorities : (int *)malloc(ev->num_mimes * sizeof(int));
        if (!prio_arr) return;
        // First pass: filter droppable MIME types and cache priorities
        for (size_t i = 0; i < ev->num_mimes; i++) {
            int prio = is_droppable_mime(ev->mimes[i]);
            if (prio > 0) {
                // Move this mime to the new_count position
                if (new_count != i) { SWAP(ev->mimes[i], ev->mimes[new_count]); }
                prio_arr[new_count] = prio;
                new_count++;
            }
        }
        // Second pass: sort by cached priorities (descending)
        for (size_t i = 0; i + 1 < new_count; i++) {
            for (size_t j = i + 1; j < new_count; j++) {
                if (prio_arr[j] > prio_arr[i]) {
                    SWAP(ev->mimes[i], ev->mimes[j]);
                    SWAP(prio_arr[i], prio_arr[j]);
                }
            }
        }
        if (prio_arr != priorities) free(prio_arr);
        ev->num_mimes = new_count;
    }
}

static void
read_drop_data(GLFWwindow *window, GLFWDropEvent *ev) {
    RAII_PyObject(chunk, PyBytes_FromStringAndSize(NULL, 8192));
#define finish(ok)                                                                     \
    ev->finish_drop(window, ok ? GLFW_DRAG_OPERATION_COPY : GLFW_DRAG_OPERATION_NONE); \
    Py_CLEAR(global_state.drop_dest.data);                                             \
    if (PyErr_Occurred()) PyErr_Print()
    if (!chunk) {
        finish(false);
        return;
    }
    ssize_t ret = ev->read_data(window, ev, PyBytes_AS_STRING(chunk), PyBytes_GET_SIZE(chunk));
    if (ret == 0) {
        global_state.drop_dest.num_left--;
        if (!global_state.drop_dest.num_left) {
#ifdef __APPLE__
            // Files dropped as file promises are fulfilled into a temp dir that is deleted
            // when the drop ends. Since their paths are what is given to the program running
            // in the window, keep them alive for a while, see Boss.dropped_file_promises_dir()
            if (glfwCocoaPreserveDroppedFilePromises) {
                const char *promises_dir = glfwCocoaPreserveDroppedFilePromises(window);
                if (promises_dir && promises_dir[0]) call_boss(dropped_file_promises_dir, "s", promises_dir);
            }
#endif
            WINDOW_CALLBACK(
                on_drop,
                "OOii",
                global_state.drop_dest.data,
                Py_False,
                global_state.callback_os_window->last_drag_event.x,
                global_state.callback_os_window->last_drag_event.y);
            finish(true);
        }
    } else if (ret > 0) {
        _PyBytes_Resize(&chunk, ret);
        PyObject *data = chunk;
        RAII_PyObject(existing, PyDict_GetItemString(global_state.drop_dest.data, ev->mimes[0]));
        if (existing) {
            existing = Py_NewRef(existing); // because PyBytes_Concat steals a reference
            PyBytes_Concat(&existing, chunk);
            data = existing;
        }
        if (!data || PyDict_SetItemString(global_state.drop_dest.data, ev->mimes[0], data) != 0) { finish(false); }
    } else {
        int posix_errno = -ret;
        WINDOW_CALLBACK(
            on_drop, "iOii", posix_errno, Py_False, global_state.callback_os_window->last_drag_event.x, global_state.callback_os_window->last_drag_event.y);
        finish(false);
    }
#undef finish
}

void
register_mimes_for_drop(OSWindow *w, const char **mimes, size_t sz) {
    (void)w;
    (void)mimes;
    (void)sz;
#ifdef __APPLE__
    if (w->handle) glfwCocoaRegisterMIMETypes(w->handle, mimes, sz);
#endif
}

int
request_drop_data(OSWindow *w, id_type wid, const char *mime) {
    global_state.drop_dest.client_window_data_request = wid;
    if (w->handle) return glfwRequestDropData(w->handle, mime);
    return ENOENT;
}

static void
drop_dest_callback(GLFWwindow *window, GLFWDropEvent *ev) {
    if (!set_callback_window(window)) return;
    OSWindow *os_window = global_state.callback_os_window;
    const id_type os_window_id = os_window->id;
    Window *w = NULL;
    id_type wid = global_state.mouse_hover_in_window;
    bool is_kitty_ui_drag = false;
    for (size_t i = 0; i < ev->num_mimes; i++) {
        if (is_droppable_mime(ev->mimes[i]) >= TAB_DRAG_MIME_NUMBER) {
            is_kitty_ui_drag = true;
            break;
        }
    }
    bool is_client_drop = !is_kitty_ui_drag && wid && (w = window_for_window_id(wid)) && w->drop.wanted;
    const id_type modal_id = modal_window_id(os_window);
    if (modal_id && !is_kitty_ui_drag) {
        // Nothing can be dropped while a modal popup gets all input. Drags of
        // kitty tabs and windows are allowed to finish, as they are with the
        // mouse, refusing their drop would detach them into a new OS window.
        switch (ev->type) {
            case GLFW_DROP_ENTER:
            case GLFW_DROP_MOVE:
            case GLFW_DROP_STATUS_UPDATE:
            case GLFW_DROP_DROP:
                // The windows the drag was over before the popup appeared are told it has left
                for (size_t tc = 0; tc < os_window->num_tabs; tc++) {
                    Tab *t = os_window->tabs + tc;
                    for (size_t i = 0; i < t->num_windows; i++) {
                        if (t->windows[i].drop.hovered) drop_left_child(t->windows + i);
                    }
                }
                if (ev->type == GLFW_DROP_DROP) {
                    call_boss(modal_input_blocked, "K", modal_id);
                    ev->finish_drop(window, GLFW_DRAG_OPERATION_NONE);
                } else {
                    ev->num_mimes = 0;
                    zero_at_ptr(&ev->operation);
                }
                return;
            default: break;
        }
    }
    switch (ev->type) {
        case GLFW_DROP_ENTER:
        case GLFW_DROP_MOVE:
            global_state.drop_dest.drop_has_happened = false;
            global_state.drop_dest.os_window_id = os_window->id;
            on_mouse_position_update(ev->xpos, ev->ypos, 0);
            // The mouse event handlers can run Python code that creates OS windows, re-allocating the array of OS windows
            if (!(os_window = os_window_for_id(os_window_id))) break;
            os_window->last_drag_event.x = (int)os_window->mouse_x;
            os_window->last_drag_event.y = (int)os_window->mouse_y;
            // Re-evaluate which kitty window is now under the cursor after the
            // position update, so that drag enter/leave events are sent to the
            // correct kitty window when the drag crosses a kitty window boundary
            // within the same OS window.
            wid = global_state.mouse_hover_in_window;
            w = wid ? window_for_window_id(wid) : NULL;
            is_client_drop = !is_kitty_ui_drag && wid && w && w->drop.wanted;
            global_state.drop_dest.allowed_ops = ev->operation.source_actions;
            if (is_client_drop) {
                drop_move_on_child(w, ev->mimes, ev->num_mimes, false);
                ev->num_mimes = drop_update_mimes(w, ev->mimes, ev->num_mimes);
                ev->operation.allowed = w->drop.accepted_operation;
                ev->operation.preferred = w->drop.accepted_operation;
                return;
            }
            call_boss(
                on_drop_move, "KiiOO", os_window->id, os_window->last_drag_event.x, os_window->last_drag_event.y, ev->from_self ? Py_True : Py_False, Py_False);
            /* fallthrough */
        case GLFW_DROP_STATUS_UPDATE:
            if (is_client_drop) {
                ev->num_mimes = drop_update_mimes(w, ev->mimes, ev->num_mimes);
                ev->operation.allowed = w->drop.accepted_operation;
                ev->operation.preferred = w->drop.accepted_operation;
            } else {
                update_allowed_mimes_for_drop(ev);
                if (ev->num_mimes == 0) zero_at_ptr(&ev->operation);
                else if (is_kitty_ui_drag) {
                    ev->operation.preferred = GLFW_DRAG_OPERATION_MOVE;
                    ev->operation.allowed = GLFW_DRAG_OPERATION_MOVE;
                } else {
                    // The dropped data is only ever copied, so prefer copy,
                    // a move would make some sources delete it. Allow move
                    // for sources that only allow moving.
                    const bool source_disallows_copy =
                        ev->operation.source_actions && !(ev->operation.source_actions & (GLFW_DRAG_OPERATION_COPY | GLFW_DRAG_OPERATION_GENERIC));
                    ev->operation.preferred = source_disallows_copy ? GLFW_DRAG_OPERATION_MOVE : GLFW_DRAG_OPERATION_COPY;
                    ev->operation.allowed = GLFW_DRAG_OPERATION_MOVE | GLFW_DRAG_OPERATION_COPY;
                }
            }
            break;
        case GLFW_DROP_LEAVE:
            global_state.drop_dest.os_window_id = 0;
            for (size_t tc = 0; tc < os_window->num_tabs; tc++) {
                Tab *t = os_window->tabs + tc;
                for (size_t i = 0; i < t->num_windows; i++) {
                    Window *w = t->windows + i;
                    if (w->drop.hovered) drop_left_child(w);
                }
            }
            call_boss(
                on_drop_move, "KiiOO", os_window->id, os_window->last_drag_event.x, os_window->last_drag_event.y, ev->from_self ? Py_True : Py_False, Py_True);
            break;
        case GLFW_DROP_DROP:
            global_state.drop_dest.drop_generation++;
            if (w && OPT(focus_follows_mouse).on_drop) {
                wid = w->id;
                call_boss(set_active_window, "KO", wid, Py_True);
                // Python code can re-allocate the arrays of windows and OS windows, and,
                // on macOS, focusing another OS window synchronously clears callback_os_window
                os_window = os_window_for_id(os_window_id);
                w = window_for_window_id(wid);
                if (!os_window || (is_client_drop && !w)) {
                    ev->finish_drop(window, GLFW_DRAG_OPERATION_NONE);
                    break;
                }
                global_state.callback_os_window = os_window;
            }
            Py_CLEAR(global_state.drop_dest.data);
            global_state.drop_dest.drop_has_happened = true;
            global_state.drop_dest.client_window_data_request = 0;
            global_state.drop_dest.os_window_id = os_window->id;
            if (is_client_drop) {
                drop_move_on_child(w, ev->mimes, ev->num_mimes, true);
                ev->num_mimes = 0; // we wait for the client to request MIMEs
            } else {
                if (ev->from_self && !global_state.drag_source.from_window) {
                    PyObject *data = global_state.drag_source.drag_data ? global_state.drag_source.drag_data : global_state.drop_dest.self_drag_data;
                    if (data) {
                        global_state.drag_source.was_dropped = true;
                        WINDOW_CALLBACK(
                            on_drop,
                            "OOii",
                            data,
                            Py_True,
                            global_state.callback_os_window->last_drag_event.x,
                            global_state.callback_os_window->last_drag_event.y);
                    } else log_error("Got a drop from self but drag_source.drag_data is NULL");
                    Py_CLEAR(global_state.drop_dest.self_drag_data);
                    ev->finish_drop(window, GLFW_DRAG_OPERATION_COPY);
                    break;
                }
                update_allowed_mimes_for_drop(ev);
                ev->num_mimes = remove_duplicate_mimes(ev->mimes, ev->num_mimes);
                global_state.drop_dest.num_left = ev->num_mimes;
                if (!global_state.drop_dest.num_left || !(global_state.drop_dest.data = PyDict_New())) { ev->finish_drop(window, GLFW_DRAG_OPERATION_NONE); }
            }
            break;
        case GLFW_DROP_DATA_AVAILABLE:
            if (global_state.drop_dest.client_window_data_request) {
                if ((w = window_for_window_id(global_state.drop_dest.client_window_data_request))) {
                    if (w->drop.getting_data_for_mime && strcmp(w->drop.getting_data_for_mime, ev->mimes[0]) == 0) {
                        char buf[3072];
                        ssize_t ret = ev->read_data(window, ev, buf, sizeof(buf));
                        drop_dispatch_data(w, ev->mimes[0], buf, ret);
                        if (ret < 0) ev->finish_drop(window, GLFW_DRAG_OPERATION_NONE);
                    }
                }
            } else {
                if (!global_state.drop_dest.data) ev->finish_drop(window, GLFW_DRAG_OPERATION_NONE);
                else read_drop_data(window, ev);
            }
            break;
    }
}

void
request_drop_status_update(OSWindow *osw) {
    if (osw && osw->handle && !global_state.drop_dest.drop_has_happened && global_state.drop_dest.os_window_id == osw->id) {
        glfwRequestDropUpdate(osw->handle);
    }
}

static void
application_close_requested_callback(int flags) {
    if (flags & GLFW_APPLICATION_CLOSE_LOGOUT) {
        global_state.logout_quit.requested = true;
        global_state.logout_quit.at = monotonic();
    }
    if (flags & GLFW_APPLICATION_CLOSE_FATAL_ERROR) {
        global_state.quit_request = IMPERATIVE_CLOSE_REQUESTED;
        global_state.quit_cause = QUIT_CAUSE_FATAL_ERROR;
        global_state.has_pending_closes = true;
        request_tick_callback();
    } else {
        if (flags & GLFW_APPLICATION_CLOSE_LOGOUT) global_state.quit_cause = QUIT_CAUSE_LOGOUT;
        if (global_state.quit_request == NO_CLOSE_REQUESTED) {
            if (!(flags & GLFW_APPLICATION_CLOSE_LOGOUT)) global_state.quit_cause = QUIT_CAUSE_OS_REQUEST;
            global_state.has_pending_closes = true;
            global_state.quit_request = CONFIRMABLE_CLOSE_REQUESTED;
            request_tick_callback();
        } else if (global_state.quit_request == CLOSE_BEING_CONFIRMED && (flags & GLFW_APPLICATION_CLOSE_LOGOUT) && !OPT(confirm_quit_on_logout)) {
            // Have the quit confirmation that is being shown skipped, so that it does not hold up the logout
            global_state.has_pending_closes = true;
            global_state.quit_request = CONFIRMABLE_CLOSE_REQUESTED;
            request_tick_callback();
        }
    }
}

#define ds (global_state.drag_source)

void
free_drag_source(void) {
    if (ds.accepted_mime_type) free(ds.accepted_mime_type);
    Py_CLEAR(ds.drag_data);
    Py_CLEAR(ds.thumbnails);
    zero_at_ptr(&ds);
}

void
cancel_current_drag_source(void) {
    if (!ds.from_os_window) return;
    OSWindow *w = os_window_for_id(ds.from_os_window);
    if (!w || !w->handle) return;
    glfwStartDrag(w->handle, NULL, 0, NULL, -3, false);
}

static void
drag_source_callback(GLFWwindow *window UNUSED, GLFWDragEvent *ev) {
#define finish                                                                           \
    {                                                                                    \
        call_boss(                                                                       \
            on_drag_source_finished,                                                     \
            "OOsiOOO",                                                                   \
            ds.was_dropped && !global_state.drop_dest.os_window_id ? Py_True : Py_False, \
            ds.was_canceled ? Py_True : Py_False,                                        \
            ds.accepted_mime_type ? ds.accepted_mime_type : "",                          \
            ds.action,                                                                   \
            ds.drag_data ? ds.drag_data : Py_None,                                       \
            ds.needs_toplevel_on_wayland ? Py_True : Py_False,                           \
            ds.was_dropped && global_state.drop_dest.os_window_id ? Py_True : Py_False); \
        free_drag_source();                                                              \
    }
    Window *w = NULL;
    bool is_client_drag = false;
    if (ds.from_window && (w = window_for_window_id(ds.from_window)) && w->drag_source.state) { is_client_drag = true; }
    // On Wayland, when compositor doesn't support top level drag protocol we get
    // a drop event for what is either a cancel or a drop on something that
    // does not accept the drop. In both of these cases we need to send the
    // client a drop cancel.
    GLFWDragEventType t = ev->type;
    if (is_client_drag && ev->drop_maybe_a_cancel) t = GLFW_DRAG_CANCELLED;

    switch (t) {
        case GLFW_DRAG_DATA_REQUEST:
            if (is_client_drag) {
                ev->err_num = 0;
                if (ev->data_sz) {
                    ev->err_num = drag_free_data(w, ev->mime_type, ev->data, ev->data_sz);
                } else {
                    ev->data = drag_get_data(w, ev->mime_type, &ev->data_sz, &ev->err_num);
                }
            } else ev->err_num = ENOENT;
            break;
        case GLFW_DRAG_ACCEPTED:
            free(ds.accepted_mime_type);
            ds.accepted_mime_type = ev->mime_type ? strdup(ev->mime_type) : NULL;
            if (is_client_drag) drag_notify(w, DRAG_NOTIFY_ACCEPTED);
            break;
        case GLFW_DRAG_ACTION_CHANGED:
            ds.action = ev->action;
            if (is_client_drag) drag_notify(w, DRAG_NOTIFY_ACTION_CHANGED);
            break;
        case GLFW_DRAG_DROPPED:
            ds.was_dropped = true;
            // On Wayland, we cant trust the value of ev->action as it is zero
            // when dropping outside any application which is a case we want to
            // handle.
            if (is_client_drag) {
                drag_notify(w, DRAG_NOTIFY_DROPPED);
            } else {
                if (global_state.drop_dest.os_window_id && ds.drag_data) {
                    Py_CLEAR(global_state.drop_dest.self_drag_data);
                    global_state.drop_dest.self_drag_data = Py_NewRef(ds.drag_data);
                }
                finish;
            }
            break;
        case GLFW_DRAG_CANCELLED:
            ds.was_canceled = true;
            /* fallthrough */
        case GLFW_DRAG_FINSHED:
            if (t == GLFW_DRAG_FINSHED) {
                ds.final_action = ev->action;
                ds.final_action_confirmed = ev->action_confirmed;
            }
            if (is_client_drag) drag_notify(w, DRAG_NOTIFY_FINISHED);
            finish break;
    }
#undef finish
}
#undef ds

int
notify_drag_data_ready(id_type os_window_id, const char *mime_type, const char *data, size_t data_sz, int type) {
    OSWindow *w = os_window_for_id(os_window_id);
    if (w && w->handle) {
        GLFWDragSourceItem item = {.mime_type = mime_type, .optional_data = data, .data_size = data_sz, .type = type};
        return glfwStartDrag(w->handle, &item, 1, NULL, -1, false);
    }
    return ENOENT;
}

static char *
get_current_selection(void) {
    if (!global_state.boss) return NULL;
    PyObject *ret = PyObject_CallMethod(global_state.boss, "get_active_selection", NULL);
    if (!ret) {
        PyErr_Print();
        return NULL;
    }
    char *ans = NULL;
    if (PyUnicode_Check(ret)) ans = strdup(PyUnicode_AsUTF8(ret));
    Py_DECREF(ret);
    return ans;
}

static bool
has_current_selection(void) {
    if (!global_state.boss) return false;
    PyObject *ret = PyObject_CallMethod(global_state.boss, "has_active_selection", NULL);
    if (!ret) {
        PyErr_Print();
        return false;
    }
    bool ans = ret == Py_True;
    Py_DECREF(ret);
    return ans;
}

void prepare_ime_position_update_event(OSWindow *osw, Window *w, Screen *screen, GLFWIMEUpdateEvent *ev);

static Screen *
screen_for_focused_window(GLFWwindow *glfw_window, OSWindow **osw_out, Window **w_out) {
    OSWindow *osw = os_window_for_glfw_window(glfw_window);
    if (!osw || !osw->is_focused || !osw->num_tabs) return NULL;
    Tab *tab = osw->tabs + osw->active_tab;
    if (!tab->num_windows) return NULL;
    Window *w = tab->windows + tab->active_window;
    if (!w->render_data.screen) return NULL;
    if (osw_out) *osw_out = osw;
    if (w_out) *w_out = w;
    return w->render_data.screen;
}

static bool
get_ime_cursor_position(GLFWwindow *glfw_window, GLFWIMEUpdateEvent *ev) {
    OSWindow *osw;
    Window *w;
    Screen *screen = screen_for_focused_window(glfw_window, &osw, &w);
    if (!screen) return false;
    prepare_ime_position_update_event(osw, w, screen, ev);
    return true;
}

static bool
get_ime_text_around_cursor(GLFWwindow *glfw_window, GLFWIMETextAroundCursor *output) {
    Screen *screen = screen_for_focused_window(glfw_window, NULL, NULL);
    if (!screen) return false;
    return screen_ime_text_around_cursor(screen, &output->before, &output->after);
}


#ifdef __APPLE__
static bool
apple_url_open_callback(const char *url) {
    set_cocoa_pending_action(LAUNCH_URLS, url);
    return true;
}


bool
draw_window_title(
    double font_sz_pts UNUSED,
    double ydpi UNUSED,
    const char *text,
    color_type fg,
    color_type bg,
    uint8_t *output_buf,
    size_t width,
    size_t height,
    size_t *actual_width) {
    static char buf[2048];
    strip_csi_(text, buf, arraysz(buf));
    if (actual_width) {
        size_t text_w = cocoa_text_width_for_single_line(buf, height);
        if (text_w > 0 && text_w < width) width = text_w;
        *actual_width = width;
    }
    return cocoa_render_line_of_text(buf, fg, bg, output_buf, width, height);
}


uint8_t *
draw_single_ascii_char(const char ch, size_t *result_width, size_t *result_height) {
    uint8_t *ans = render_single_ascii_char_as_mask(ch, result_width, result_height);
    if (PyErr_Occurred()) PyErr_Print();
    return ans;
}

#else

static FreeTypeRenderCtx bold_render_ctx = NULL, normal_render_ctx = NULL;

static FreeTypeRenderCtx
freetype_render_ctx(bool bold) {
    FreeTypeRenderCtx *which = bold ? &bold_render_ctx : &normal_render_ctx;
    if (!*which) {
        *which = create_freetype_render_context(NULL, bold, false);
        if (!*which) {
            if (PyErr_Occurred()) PyErr_Print();
            return NULL;
        }
    }
    return *which;
}

static FreeTypeRenderCtx csd_title_render_ctx = NULL;
static struct {
    char family[256];
    bool bold, italic, initialized;
} csd_title_render_ctx_key;

static FreeTypeRenderCtx
csd_title_render_ctx_for(const GLFWTitlebarFont *font) {
    const char *family = font->family ? font->family : "";
    if (csd_title_render_ctx_key.initialized && csd_title_render_ctx_key.bold == font->bold && csd_title_render_ctx_key.italic == font->italic &&
        strcmp(csd_title_render_ctx_key.family, family) == 0)
        return csd_title_render_ctx;
    // Remember failures as well, so as to not retry and report them on every redraw
    release_freetype_render_context(csd_title_render_ctx);
    csd_title_render_ctx = create_freetype_render_context(family[0] ? family : NULL, font->bold, font->italic);
    if (!csd_title_render_ctx && PyErr_Occurred()) PyErr_Print();
    snprintf(csd_title_render_ctx_key.family, sizeof(csd_title_render_ctx_key.family), "%s", family);
    csd_title_render_ctx_key.bold = font->bold;
    csd_title_render_ctx_key.italic = font->italic;
    csd_title_render_ctx_key.initialized = true;
    return csd_title_render_ctx;
}

static bool
draw_text_callback(
    GLFWwindow *window,
    const char *text,
    uint32_t fg,
    uint32_t bg,
    uint8_t *output_buf,
    size_t width,
    size_t height,
    float x_offset,
    float y_offset,
    size_t right_margin,
    bool is_single_glyph) {
    // Used only to render the title in Wayland client side decorations
    if (!set_callback_window(window)) return false;
    double xdpi, ydpi;
    get_window_dpi(window, &xdpi, &ydpi);
    const GLFWTitlebarFont font = glfwGetTitlebarFont();
    FreeTypeRenderCtx ctx = csd_title_render_ctx_for(&font);
    if (!ctx && !(ctx = freetype_render_ctx(true))) return false;
    unsigned px_sz = (unsigned)round(font.point_size * ydpi / 72. * font.text_scale);
    px_sz = MIN(px_sz, (unsigned)(height * 3 / 4));
    // Center the title
    size_t text_width = freetype_text_width_for_single_line(ctx, text, px_sz);
    size_t available = width > right_margin + (size_t)x_offset ? width - right_margin - (size_t)x_offset : 0;
    if (text_width < available) x_offset += (float)((available - text_width) / 2.);
    bool ok = render_single_line(ctx, text, px_sz, fg, bg, output_buf, width, height, x_offset, y_offset, right_margin, is_single_glyph);
    if (!ok && PyErr_Occurred()) PyErr_Print();
    return ok;
}

bool
draw_window_title(
    double font_sz_pts, double ydpi, const char *text, color_type fg, color_type bg, uint8_t *output_buf, size_t width, size_t height, size_t *actual_width) {
    FreeTypeRenderCtx ctx;
    if (!(ctx = freetype_render_ctx(false))) return false;
    static char buf[2048];
    strip_csi_(text, buf, arraysz(buf));
    unsigned px_sz = (unsigned)(font_sz_pts * ydpi / 72.);
    px_sz = MIN(px_sz, 3 * height / 4);
    if (actual_width) {
        size_t text_w = freetype_text_width_for_single_line(ctx, buf, px_sz);
        if (text_w > 0 && text_w < width) width = text_w;
        *actual_width = width;
    }
#define RGB2BGR(x) (x & 0xFF000000) | ((x & 0xFF0000) >> 16) | (x & 0x00FF00) | ((x & 0x0000FF) << 16)
    bool ok = render_single_line(ctx, buf, px_sz, RGB2BGR(fg), RGB2BGR(bg), output_buf, width, height, 0, 0, 0, false);
#undef RGB2BGR
    if (!ok && PyErr_Occurred()) PyErr_Print();
    return ok;
}

uint8_t *
draw_single_ascii_char(const char ch, size_t *result_width, size_t *result_height) {
    FreeTypeRenderCtx ctx;
    if (!(ctx = freetype_render_ctx(true))) return false;
    uint8_t *ans = render_single_ascii_char_as_mask(ctx, ch, result_width, result_height);
    if (PyErr_Occurred()) PyErr_Print();
    return ans;
}
#endif
// }}}

static void
set_glfw_mouse_cursor(GLFWwindow *w, GLFWCursorShape shape) {
    if (!cursors[shape].initialized) {
        cursors[shape].initialized = true;
        cursors[shape].glfw = glfwCreateStandardCursor(shape);
    }
    if (cursors[shape].glfw) glfwSetCursor(w, cursors[shape].glfw);
}

static void
set_glfw_mouse_pointer_shape_in_window(GLFWwindow *w, MouseShape type) {
    switch (type) {
        case INVALID_POINTER: break;
        /* start enum to glfw (auto generated by gen-key-constants.py do not edit) */
        case DEFAULT_POINTER: set_glfw_mouse_cursor(w, GLFW_DEFAULT_CURSOR); break;
        case TEXT_POINTER: set_glfw_mouse_cursor(w, GLFW_TEXT_CURSOR); break;
        case POINTER_POINTER: set_glfw_mouse_cursor(w, GLFW_POINTER_CURSOR); break;
        case HELP_POINTER: set_glfw_mouse_cursor(w, GLFW_HELP_CURSOR); break;
        case WAIT_POINTER: set_glfw_mouse_cursor(w, GLFW_WAIT_CURSOR); break;
        case PROGRESS_POINTER: set_glfw_mouse_cursor(w, GLFW_PROGRESS_CURSOR); break;
        case CROSSHAIR_POINTER: set_glfw_mouse_cursor(w, GLFW_CROSSHAIR_CURSOR); break;
        case CELL_POINTER: set_glfw_mouse_cursor(w, GLFW_CELL_CURSOR); break;
        case VERTICAL_TEXT_POINTER: set_glfw_mouse_cursor(w, GLFW_VERTICAL_TEXT_CURSOR); break;
        case MOVE_POINTER: set_glfw_mouse_cursor(w, GLFW_MOVE_CURSOR); break;
        case E_RESIZE_POINTER: set_glfw_mouse_cursor(w, GLFW_E_RESIZE_CURSOR); break;
        case NE_RESIZE_POINTER: set_glfw_mouse_cursor(w, GLFW_NE_RESIZE_CURSOR); break;
        case NW_RESIZE_POINTER: set_glfw_mouse_cursor(w, GLFW_NW_RESIZE_CURSOR); break;
        case N_RESIZE_POINTER: set_glfw_mouse_cursor(w, GLFW_N_RESIZE_CURSOR); break;
        case SE_RESIZE_POINTER: set_glfw_mouse_cursor(w, GLFW_SE_RESIZE_CURSOR); break;
        case SW_RESIZE_POINTER: set_glfw_mouse_cursor(w, GLFW_SW_RESIZE_CURSOR); break;
        case S_RESIZE_POINTER: set_glfw_mouse_cursor(w, GLFW_S_RESIZE_CURSOR); break;
        case W_RESIZE_POINTER: set_glfw_mouse_cursor(w, GLFW_W_RESIZE_CURSOR); break;
        case EW_RESIZE_POINTER: set_glfw_mouse_cursor(w, GLFW_EW_RESIZE_CURSOR); break;
        case NS_RESIZE_POINTER: set_glfw_mouse_cursor(w, GLFW_NS_RESIZE_CURSOR); break;
        case NESW_RESIZE_POINTER: set_glfw_mouse_cursor(w, GLFW_NESW_RESIZE_CURSOR); break;
        case NWSE_RESIZE_POINTER: set_glfw_mouse_cursor(w, GLFW_NWSE_RESIZE_CURSOR); break;
        case ZOOM_IN_POINTER: set_glfw_mouse_cursor(w, GLFW_ZOOM_IN_CURSOR); break;
        case ZOOM_OUT_POINTER: set_glfw_mouse_cursor(w, GLFW_ZOOM_OUT_CURSOR); break;
        case ALIAS_POINTER: set_glfw_mouse_cursor(w, GLFW_ALIAS_CURSOR); break;
        case COPY_POINTER: set_glfw_mouse_cursor(w, GLFW_COPY_CURSOR); break;
        case NOT_ALLOWED_POINTER: set_glfw_mouse_cursor(w, GLFW_NOT_ALLOWED_CURSOR); break;
        case NO_DROP_POINTER: set_glfw_mouse_cursor(w, GLFW_NO_DROP_CURSOR); break;
        case GRAB_POINTER: set_glfw_mouse_cursor(w, GLFW_GRAB_CURSOR); break;
        case GRABBING_POINTER:
            set_glfw_mouse_cursor(w, GLFW_GRABBING_CURSOR);
            break;
            /* end enum to glfw */
    }
}

void
set_mouse_cursor(MouseShape type) {
    // Headless mock OS windows have no native cursor.
    if (global_state.callback_os_window && global_state.callback_os_window->handle) {
        GLFWwindow *w = (GLFWwindow *)global_state.callback_os_window->handle;
        set_glfw_mouse_pointer_shape_in_window(w, type);
    }
}

static GLFWimage logo = {0};

static PyObject *
set_default_window_icon(PyObject UNUSED *self, PyObject *args) {
    size_t sz;
    unsigned int width, height;
    const char *path;
    uint8_t *data;
    if (!PyArg_ParseTuple(args, "s", &path)) return NULL;
    if (png_path_to_bitmap(path, &data, &width, &height, &sz)) {
#ifndef __APPLE__
        if (!global_state.is_wayland && (width > 128 || height > 128)) {
            return PyErr_Format(
                PyExc_ValueError,
                "The window icon is too large (%dx%d). On X11 max window icon size is: 128x128. Create a file called ~/.config/kitty.app-128.png containing a "
                "128x128 image to use as the window icon on X11.",
                width,
                height);
        }
#endif
        logo.width = width;
        logo.height = height;
        logo.pixels = data;
    }
    Py_RETURN_NONE;
}

static PyObject *
set_os_window_icon(PyObject UNUSED *self, PyObject *args) {
    size_t sz;
    unsigned int width, height;
    PyObject *what = NULL;
    uint8_t *data;
    unsigned long long id;
    if (!PyArg_ParseTuple(args, "K|O", &id, &what)) return NULL;
    OSWindow *os_window = os_window_for_id(id);
    if (!os_window) {
        PyErr_Format(PyExc_KeyError, "No OS Window with id: %llu", id);
        return NULL;
    }
    if (os_window->is_layer_shell && global_state.is_wayland) Py_RETURN_NONE;
    if (!what || what == Py_None) {
        glfwSetWindowIcon(os_window->handle, 0, NULL);
        Py_RETURN_NONE;
    }
    if (PyUnicode_Check(what)) {
        const char *path = PyUnicode_AsUTF8(what);
        if (png_path_to_bitmap(path, &data, &width, &height, &sz)) {
            GLFWimage img = {.pixels = data, .width = width, .height = height};
            glfwSetWindowIcon(os_window->handle, 1, &img);
            free(data);
        } else {
            PyErr_Format(PyExc_ValueError, "%s is not a valid PNG image", path);
            return NULL;
        }
        Py_RETURN_NONE;
    }
    RAII_PY_BUFFER(buf);
    if (!PyArg_ParseTuple(args, "Ky*", &id, &buf)) return NULL;
    if (png_from_data(buf.buf, buf.len, "<data>", &data, &width, &height, &sz)) {
        GLFWimage img = {.pixels = data, .width = width, .height = height};
        glfwSetWindowIcon(os_window->handle, 1, &img);
    } else {
        PyErr_Format(PyExc_ValueError, "The supplied data of %lu bytes is not a valid PNG image", (unsigned long)buf.len);
        return NULL;
    }
    Py_RETURN_NONE;
}


// Makes the GPU surface of the OS Window current, returning the previously
// current surface if it was changed, zero otherwise
gpu_surface_t
make_os_window_context_current(OSWindow *w) {
    gpu_surface_t current = gpu_get_current_surface();
    if (w->gpu_surface != current) {
        if (!gpu_make_surface_current(w->gpu_surface))
            log_error("Failed to make the GPU surface of OS Window: %llu current with error: %s", w->id, gpu_last_error());
        return current;
    }
    return GPU_NULL_HANDLE;
}

void
get_os_window_size(OSWindow *os_window, int *w, int *h, int *fw, int *fh) {
    if (w && h) glfwGetWindowSize(os_window->handle, w, h);
    if (fw && fh) glfwGetFramebufferSize(os_window->handle, fw, fh);
}

void
set_os_window_size(OSWindow *os_window, int x, int y) {
    glfwSetWindowSize(os_window->handle, x, y);
}

void
get_os_window_pos(OSWindow *os_window, int *x, int *y) {
    glfwGetWindowPos(os_window->handle, x, y);
}

void
set_os_window_pos(OSWindow *os_window, int x, int y) {
    glfwSetWindowPos(os_window->handle, x, y);
}

static void
dpi_from_scale(float xscale, float yscale, double *xdpi, double *ydpi) {
#ifdef __APPLE__
    const double factor = 72.0;
#else
    const double factor = 96.0;
#endif
    *xdpi = xscale * factor;
    *ydpi = yscale * factor;
}

static void
get_window_content_scale(GLFWwindow *w, float *xscale, float *yscale, double *xdpi, double *ydpi) {
    // if you change this function also change createSurface() in wl_window.c
    *xscale = 1;
    *yscale = 1;
    if (w) glfwGetWindowContentScale(w, xscale, yscale);
    else {
        GLFWmonitor *monitor = glfwGetPrimaryMonitor();
        if (monitor) glfwGetMonitorContentScale(monitor, xscale, yscale);
    }
    // check for zero, negative, NaN or excessive values of xscale/yscale
    if (*xscale <= 0.0001 || *xscale != *xscale || *xscale >= 24) *xscale = 1.0;
    if (*yscale <= 0.0001 || *yscale != *yscale || *yscale >= 24) *yscale = 1.0;
    dpi_from_scale(*xscale, *yscale, xdpi, ydpi);
}

static void
get_window_dpi(GLFWwindow *w, double *x, double *y) {
    float xscale, yscale;
    get_window_content_scale(w, &xscale, &yscale, x, y);
}

void
get_os_window_content_scale(OSWindow *os_window, double *xdpi, double *ydpi, float *xscale, float *yscale) {
    get_window_content_scale(os_window->handle, xscale, yscale, xdpi, ydpi);
}

static void
do_toggle_fullscreen(OSWindow *w, unsigned int flags, bool restore_sizes) {
    int width, height, x, y;
    glfwGetWindowSize(w->handle, &width, &height);
    if (!global_state.is_wayland) glfwGetWindowPos(w->handle, &x, &y);
    bool was_maximized = glfwGetWindowAttrib(w->handle, GLFW_MAXIMIZED);
    if (glfwToggleFullscreen(w->handle, flags)) {
        w->before_fullscreen.is_set = true;
        w->before_fullscreen.w = width;
        w->before_fullscreen.h = height;
        w->before_fullscreen.x = x;
        w->before_fullscreen.y = y;
        w->before_fullscreen.was_maximized = was_maximized;
        // a resize might not have been processed yet
        w->windowed_size.w = width;
        w->windowed_size.h = height;
        if (!global_state.is_wayland && !global_state.is_apple) {
            w->windowed_position.x = x;
            w->windowed_position.y = y;
            w->windowed_position.is_set = true;
        }
        return;
    }
    if (w->before_fullscreen.is_set && restore_sizes) {
        glfwSetWindowSize(w->handle, w->before_fullscreen.w, w->before_fullscreen.h);
        if (!global_state.is_wayland) glfwSetWindowPos(w->handle, w->before_fullscreen.x, w->before_fullscreen.y);
        if (w->before_fullscreen.was_maximized) glfwMaximizeWindow(w->handle);
    }
}

// Returns false if the OS Window cannot be made fullscreen
static bool
toggle_fullscreen_for_os_window(OSWindow *w) {
    if (!w || !w->handle) return false;
    if (!w->is_layer_shell) {
#ifdef __APPLE__
        if (!OPT(macos_traditional_fullscreen)) do_toggle_fullscreen(w, 1, false);
        else do_toggle_fullscreen(w, OPT(macos_fullscreen_ignore_safe_area_insets) ? 2u : 0u, true);
#else
        do_toggle_fullscreen(w, 0, true);
#endif
        return true;
    }
    const GLFWLayerShellConfig *prev = glfwGetLayerShellConfig(w->handle);
    if (!prev) return false;
    GLFWLayerShellConfig lsc;
    memcpy(&lsc, prev, sizeof(lsc));
    if (prev->type == GLFW_LAYER_SHELL_OVERLAY || prev->type == GLFW_LAYER_SHELL_TOP) {
        if (prev->was_toggled_to_fullscreen) {
            lsc.edge = prev->previous.edge;
            lsc.requested_bottom_margin = prev->previous.requested_bottom_margin;
            lsc.requested_top_margin = prev->previous.requested_top_margin;
            lsc.requested_left_margin = prev->previous.requested_left_margin;
            lsc.requested_right_margin = prev->previous.requested_right_margin;
            lsc.was_toggled_to_fullscreen = false;
            glfwSetLayerShellConfig(w->handle, &lsc);
            return true;
        }
        lsc.edge = GLFW_EDGE_CENTER;
        lsc.previous.edge = prev->edge;
        lsc.previous.requested_right_margin = prev->requested_right_margin;
        lsc.previous.requested_left_margin = prev->requested_left_margin;
        lsc.previous.requested_top_margin = prev->requested_top_margin;
        lsc.previous.requested_bottom_margin = prev->requested_bottom_margin;
        lsc.requested_bottom_margin = 0;
        lsc.requested_top_margin = 0;
        lsc.requested_left_margin = 0;
        lsc.requested_right_margin = 0;
        lsc.was_toggled_to_fullscreen = true;
        glfwSetLayerShellConfig(w->handle, &lsc);
        return true;
    }
    return false;
}

bool
is_os_window_fullscreen(OSWindow *w) {
    unsigned int flags = 0;
    if (!w || !w->handle) return false;
    if (w->is_layer_shell) {
        const GLFWLayerShellConfig *c = glfwGetLayerShellConfig(w->handle);
        return c && c->was_toggled_to_fullscreen;
    }
#ifdef __APPLE__
    if (!OPT(macos_traditional_fullscreen)) flags = 1;
#endif
    return glfwIsFullscreen(w->handle, flags);
}

// True for an OS Window that was created fullscreen but is not yet fullscreen
bool
is_os_window_fullscreen_pending(OSWindow *w) {
#ifdef __APPLE__
    return w && w->handle && !w->is_layer_shell && glfwCocoaIsFullscreenPending(w->handle);
#else
    (void)w;
    return false;
#endif
}

static bool
toggle_maximized_for_os_window(OSWindow *w) {
    bool maximized = false;
    if (w && w->handle && !w->is_layer_shell) {
        if (glfwGetWindowAttrib(w->handle, GLFW_MAXIMIZED)) {
            glfwRestoreWindow(w->handle);
        } else {
            glfwMaximizeWindow(w->handle);
            maximized = true;
        }
    }
    return maximized;
}

static void
change_state_for_os_window(OSWindow *w, int state) {
    if (!w || !w->handle) return;
    switch (state) {
        case WINDOW_MAXIMIZED:
            if (!w->is_layer_shell) glfwMaximizeWindow(w->handle);
            break;
        case WINDOW_MINIMIZED:
            if (!w->is_layer_shell) glfwIconifyWindow(w->handle);
            break;
        case WINDOW_FULLSCREEN:
            if (!is_os_window_fullscreen(w)) toggle_fullscreen_for_os_window(w);
            break;
        case WINDOW_NORMAL:
            if (is_os_window_fullscreen(w)) toggle_fullscreen_for_os_window(w);
            else if (!w->is_layer_shell) glfwRestoreWindow(w->handle);
            break;
        case WINDOW_HIDDEN: glfwHideWindow(w->handle); break;
    }
    update_os_window_visibility_reports(w);
}

#ifdef __APPLE__

static int
filter_option(int key UNUSED, int mods, unsigned int native_key UNUSED, unsigned long flags) {
    mods &= ~(GLFW_MOD_NUM_LOCK | GLFW_MOD_CAPS_LOCK);
    if ((mods == GLFW_MOD_ALT) || (mods == (GLFW_MOD_ALT | GLFW_MOD_SHIFT))) {
        if (OPT(macos_option_as_alt) == 3) return 1;
        if (cocoa_alt_option_key_pressed(flags)) return 1;
    }
    return 0;
}

static bool
on_application_reopen(int has_visible_windows) {
    if (cocoa_yield_reopen_to_other_instance()) return false;
    if (has_visible_windows) return true;
    set_cocoa_pending_action(NEW_OS_WINDOW, NULL);
    return false;
}

static bool
intercept_cocoa_fullscreen(GLFWwindow *w) {
    if (!set_callback_window(w)) return false;
    if (!OPT(macos_traditional_fullscreen)) {
        OSWindow *osw = global_state.callback_os_window;
        const bool is_fullscreen = is_os_window_fullscreen(osw);
        if (!is_fullscreen) {
            // Remember the geometry from before macOS makes the window fullscreen, as do_toggle_fullscreen() does
            glfwGetWindowSize(w, &osw->before_fullscreen.w, &osw->before_fullscreen.h);
            glfwGetWindowPos(w, &osw->before_fullscreen.x, &osw->before_fullscreen.y);
            osw->before_fullscreen.was_maximized = glfwGetWindowAttrib(w, GLFW_MAXIMIZED);
            osw->before_fullscreen.is_set = true;
            osw->windowed_size.w = osw->before_fullscreen.w;
            osw->windowed_size.h = osw->before_fullscreen.h;
        }
        // In non traditional fullscreen macOS forces the window to opaque
        osw->background_opacity.os_forces_opaque = !is_fullscreen;
        return false;
    }
    // macOS Split View uses Cocoa fullscreen internally, so the window
    // can end up with NSWindowStyleMaskFullScreen set even when
    // macos_traditional_fullscreen is enabled. Redirecting to traditional
    // fullscreen would crash in setStyleMask: (see #9572).
    if (glfwIsFullscreen(w, 1)) {
        global_state.callback_os_window->background_opacity.os_forces_opaque = false;
        return false;
    }
    toggle_fullscreen_for_os_window(global_state.callback_os_window);
    global_state.callback_os_window = NULL;
    return true;
}

static void
cocoa_fullscreen_changed(GLFWwindow *w, bool is_fullscreen) {
    // Not using set_callback_window() as this can be called from within other callbacks
    OSWindow *osw = os_window_for_glfw_window(w);
    if (!osw) return;
    // intercept_cocoa_fullscreen() assumes the transition will succeed, which it might not
    const bool os_forces_opaque = is_fullscreen && !OPT(macos_traditional_fullscreen);
    if (osw->background_opacity.os_forces_opaque != os_forces_opaque) {
        osw->background_opacity.os_forces_opaque = os_forces_opaque;
        osw->redraw_count = 1;
        request_tick_callback();
    }
}
#endif

static void
init_window_chrome_state(WindowChromeState *s, color_type active_window_bg, float background_opacity) {
    zero_at_ptr(s);
    const bool should_blur = background_opacity < 1.f && OPT(background_blur) > 0;
#define SET_TCOL(val)                               \
    s->use_system_color = false;                    \
    switch (val & 0xff) {                           \
        case 0:                                     \
            s->use_system_color = true;             \
            s->color = active_window_bg;            \
            break;                                  \
        case 1: s->color = active_window_bg; break; \
        default: s->color = val >> 8; break;        \
    }

#ifdef __APPLE__
    if (OPT(macos_titlebar_color) < 0) {
        s->use_system_color = true;
        s->system_color = -OPT(macos_titlebar_color);
    } else {
        unsigned long val = OPT(macos_titlebar_color);
        SET_TCOL(val);
    }
    s->macos_colorspace = OPT(macos_colorspace);
    s->resizable = OPT(macos_window_resizable);
#else
    if (global_state.is_wayland) { SET_TCOL(OPT(wayland_titlebar_color)); }
#endif
    s->background_blur = should_blur ? OPT(background_blur) : 0;
    s->hide_window_decorations = OPT(hide_window_decorations);
    s->show_title_in_titlebar = (OPT(macos_show_window_title_in) & WINDOW) != 0;
    s->background_opacity = background_opacity;
}

static void
apply_window_chrome_state(GLFWwindow *w, WindowChromeState new_state, int width, int height, bool window_decorations_changed) {
#ifdef __APPLE__
    glfwCocoaSetWindowChrome(
        w,
        new_state.color,
        new_state.use_system_color,
        new_state.system_color,
        new_state.background_blur,
        new_state.hide_window_decorations,
        new_state.show_title_in_titlebar,
        new_state.macos_colorspace,
        new_state.background_opacity,
        new_state.resizable);
    // Need to resize the window again after hiding decorations or title bar to take up screen space
    if (window_decorations_changed) glfwSetWindowSize(w, width, height);
#else
    if (global_state.is_wayland && glfwWaylandSetTitlebarHidden) {
        bool titlebar_only = (new_state.hide_window_decorations & 2) != 0;
        glfwWaylandSetTitlebarHidden(w, titlebar_only);
    }
    if (window_decorations_changed) {
        bool hide_window_decorations = new_state.hide_window_decorations & 1;
        glfwSetWindowAttrib(w, GLFW_DECORATED, !hide_window_decorations);
        glfwSetWindowSize(w, width, height);
    }
    glfwSetWindowBlur(w, new_state.background_blur);
    if (global_state.is_wayland) {
        if (glfwWaylandSetTitlebarColor) glfwWaylandSetTitlebarColor(w, new_state.color, new_state.use_system_color);
    }
#endif
}

void
set_os_window_chrome(OSWindow *w) {
    if (!w->handle || w->is_layer_shell) return;
    color_type bg = OPT(background);
    if (w->num_tabs > w->active_tab) {
        Tab *tab = w->tabs + w->active_tab;
        if (tab->num_windows > tab->active_window) {
            Window *window = tab->windows + tab->active_window;
            ColorProfile *c;
            if (window->render_data.screen && (c = window->render_data.screen->color_profile)) {
                bg = colorprofile_to_color(c, c->overridden.default_bg, c->configured.default_bg).rgb;
            }
        }
    }

    WindowChromeState new_state;
    init_window_chrome_state(&new_state, bg, effective_os_window_alpha(w));
    if (memcmp(&new_state, &w->last_window_chrome, sizeof(WindowChromeState)) != 0) {
        int width, height;
        glfwGetWindowSize(w->handle, &width, &height);
        bool window_decorations_changed = new_state.hide_window_decorations != w->last_window_chrome.hide_window_decorations;
        apply_window_chrome_state(w->handle, new_state, width, height, window_decorations_changed);
        w->last_window_chrome = new_state;
    }
}

static PyObject *
native_window_handle(GLFWwindow *w) {
#ifdef __APPLE__
    void *ans = glfwGetCocoaWindow(w);
    return PyLong_FromVoidPtr(ans);
#endif
    if (glfwGetX11Window) return PyLong_FromUnsignedLong(glfwGetX11Window(w));
    return Py_None;
}

static PyObject *edge_spacing_func = NULL;

static double
edge_spacing(GLFWEdge which) {
    const char *edge = "top";
    switch (which) {
        case GLFW_EDGE_TOP: edge = "top"; break;
        case GLFW_EDGE_BOTTOM: edge = "bottom"; break;
        case GLFW_EDGE_LEFT: edge = "left"; break;
        case GLFW_EDGE_RIGHT: edge = "right"; break;
        case GLFW_EDGE_CENTER:
        case GLFW_EDGE_NONE:
        case GLFW_EDGE_CENTER_SIZED: return 0;
    }
    if (!edge_spacing_func) {
        log_error("Attempt to call edge_spacing() without first setting edge_spacing_func");
        return 100;
    }
    RAII_PyObject(ret, PyObject_CallFunction(edge_spacing_func, "s", edge));
    if (!ret) {
        PyErr_Print();
        return 100;
    }
    if (!PyFloat_Check(ret)) {
        log_error("edge_spacing_func() return something other than a float");
        return 100;
    }
    return PyFloat_AsDouble(ret);
}

static void
calculate_layer_shell_window_size(
    GLFWwindow *window,
    float xscale,
    float yscale,
    unsigned *cell_width,
    unsigned *cell_height,
    double *left_edge_spacing,
    double *top_edge_spacing,
    double *right_edge_spacing,
    double *bottom_edge_spacing) {
    OSWindow *os_window = os_window_for_glfw_window(window);
    double xdpi, ydpi;
    dpi_from_scale(xscale, yscale, &xdpi, &ydpi);
    FONTS_DATA_HANDLE fonts_data = load_fonts_data(os_window ? os_window->fonts_data->font_sz_in_pts : OPT(font_size), xdpi, ydpi);
    *cell_width = fonts_data->fcm.cell_width;
    *cell_height = fonts_data->fcm.cell_height;
    double x_factor = xdpi / 72., y_factor = ydpi / 72.;
    *left_edge_spacing = edge_spacing(GLFW_EDGE_LEFT) * x_factor;
    *top_edge_spacing = edge_spacing(GLFW_EDGE_TOP) * y_factor;
    *right_edge_spacing = edge_spacing(GLFW_EDGE_RIGHT) * x_factor;
    *bottom_edge_spacing = edge_spacing(GLFW_EDGE_BOTTOM) * y_factor;
}

static PyObject *
layer_shell_config_to_python(const GLFWLayerShellConfig *c) {
    RAII_PyObject(ans, PyDict_New());
    if (!ans) return ans;
#define fl(x) PyLong_FromLong((long)x)
#define fu(x) PyLong_FromUnsignedLong((unsigned long)x)
#define b(x) Py_NewRef(x ? Py_True : Py_False)
#define A(attr, convert)                   \
    RAII_PyObject(attr, convert(c->attr)); \
    if (!attr) return NULL;                \
    if (PyDict_SetItemString(ans, #attr, attr) != 0) return NULL;
    A(type, fl);
    A(output_name, PyUnicode_FromString);
    A(edge, fl);
    A(focus_policy, fl);
    A(x_size_in_cells, fu);
    A(y_size_in_cells, fu);
    A(x_size_in_pixels, fu);
    A(y_size_in_pixels, fu);
    A(requested_top_margin, fl);
    A(requested_left_margin, fl);
    A(requested_bottom_margin, fl);
    A(requested_right_margin, fl);
    A(requested_exclusive_zone, fl);
    A(hide_on_focus_loss, b)
    A(override_exclusive_zone, b);
#undef A
#undef fl
#undef fu
#undef b
    return Py_NewRef(ans);
}

static bool
layer_shell_config_from_python(PyObject *p, GLFWLayerShellConfig *ans) {
    memset(ans, 0, sizeof(GLFWLayerShellConfig));
    ans->size_callback = calculate_layer_shell_window_size;
#define A(attr, type_check, convert)                                        \
    RAII_PyObject(attr, PyObject_GetAttrString(p, #attr));                  \
    if (attr == NULL) return false;                                         \
    if (!type_check(attr)) {                                                \
        PyErr_SetString(PyExc_TypeError, #attr " not of the correct type"); \
        return false;                                                       \
    };                                                                      \
    ans->attr = convert(attr);
    A(type, PyLong_Check, PyLong_AsLong);
    A(edge, PyLong_Check, PyLong_AsLong);
    A(focus_policy, PyLong_Check, PyLong_AsLong);
    A(x_size_in_cells, PyLong_Check, PyLong_AsUnsignedLong);
    A(y_size_in_cells, PyLong_Check, PyLong_AsUnsignedLong);
    A(x_size_in_pixels, PyLong_Check, PyLong_AsUnsignedLong);
    A(y_size_in_pixels, PyLong_Check, PyLong_AsUnsignedLong);
    A(requested_top_margin, PyLong_Check, PyLong_AsLong);
    A(requested_left_margin, PyLong_Check, PyLong_AsLong);
    A(requested_bottom_margin, PyLong_Check, PyLong_AsLong);
    A(requested_right_margin, PyLong_Check, PyLong_AsLong);
    A(requested_exclusive_zone, PyLong_Check, PyLong_AsLong);
    A(override_exclusive_zone, PyBool_Check, PyLong_AsLong);
    A(hide_on_focus_loss, PyBool_Check, PyLong_AsLong);
#undef A
#define A(attr)                                                             \
    {                                                                       \
        RAII_PyObject(attr, PyObject_GetAttrString(p, #attr));              \
        if (attr == NULL) return false;                                     \
        if (!PyUnicode_Check(attr)) {                                       \
            PyErr_SetString(PyExc_TypeError, #attr " not a string");        \
            return false;                                                   \
        };                                                                  \
        Py_ssize_t sz;                                                      \
        const char *t = PyUnicode_AsUTF8AndSize(attr, &sz);                 \
        if (sz > (ssize_t)sizeof(ans->attr) - 1) {                          \
            PyErr_Format(PyExc_ValueError, "%s: %s is too long", #attr, t); \
            return false;                                                   \
        }                                                                   \
        memcpy(ans->attr, t, sz);                                           \
    }

    A(output_name);
    return true;
#undef A
}

static void
os_window_update_size_increments(OSWindow *window) {
    if (OPT(resize_in_steps)) {
        if (window->handle && window->fonts_data)
            glfwSetWindowSizeIncrements(window->handle, window->fonts_data->fcm.cell_width, window->fonts_data->fcm.cell_height);
    } else {
        if (window->handle) glfwSetWindowSizeIncrements(window->handle, GLFW_DONT_CARE, GLFW_DONT_CARE);
    }
}


// Borrowed reference to the get_window_size callable, valid only for the
// duration of a create_os_window() call. Used by the Wayland initial-size hook
// below, which fires synchronously from inside glfwCreateWindow().
static PyObject *initial_window_size_py_callback = NULL;

static void
wayland_initial_size_callback(GLFWwindow *window UNUSED, float xscale, float yscale, int *width, int *height) {
    // The compositor has told us the real scale before the window is mapped;
    // recompute the cell-based logical size for that scale so the window is
    // mapped at the correct size in the first place.
    if (!initial_window_size_py_callback) return;
    double xdpi, ydpi;
    dpi_from_scale(xscale, yscale, &xdpi, &ydpi);
    FONTS_DATA_HANDLE fonts_data = load_fonts_data(OPT(font_size), xdpi, ydpi);
    if (!fonts_data) return;
    PyObject *ret = PyObject_CallFunction(
        initial_window_size_py_callback,
        "IIddff",
        fonts_data->fcm.cell_width,
        fonts_data->fcm.cell_height,
        fonts_data->logical_dpi_x,
        fonts_data->logical_dpi_y,
        xscale,
        yscale);
    if (ret) {
        int w = PyLong_AsLong(PyTuple_GET_ITEM(ret, 0)), h = PyLong_AsLong(PyTuple_GET_ITEM(ret, 1));
        if (!PyErr_Occurred() && w > 0 && h > 0) {
            *width = w;
            *height = h;
        } else PyErr_Clear();
        Py_DECREF(ret);
    } else PyErr_Clear();
}

static void
set_window_creation_error(bool is_panel) {
    const char *desc = NULL;
    glfwGetError(&desc);
    if (is_panel) {
        PyErr_Format(
            PyExc_OSError,
            "Failed to create panel window%s%s. This usually happens because the window manager/compositor does not support the features "
            "needed for panels. See https://sw.kovidgoyal.net/kitty/kittens/panel/#compatibility-with-various-platforms",
            desc ? " with error: " : "",
            desc ? desc : "");
    } else {
        PyErr_Format(PyExc_OSError, "Failed to create GLFWwindow%s%s", desc ? " with error: " : "", desc ? desc : "");
    }
}

static bool
is_visible_on_a_monitor(int x, int y, int width, int height) {
    int count = 0;
    GLFWmonitor **monitors = glfwGetMonitors(&count);
    if (count <= 0 || !monitors) return true;
    for (int i = 0; i < count; i++) {
        int mx, my, mw, mh;
        glfwGetMonitorWorkarea(monitors[i], &mx, &my, &mw, &mh);
        if (x < mx + mw && mx < x + width && y < my + mh && my < y + height) return true;
    }
    return false;
}

typedef char GPUFailure[2048];

static void
describe_gpu_failure(GPUFailure failure, const char *what) {
    snprintf(failure, sizeof(GPUFailure), "Failed to %s with the %s GPU driver with error: %s", what, gpu_driver_name(), gpu_last_error());
}

// Called when the GPU driver fails while creating the first window, before
// any GPU resources exist, to switch to the next GPU driver, see the
// gpu_driver option. Any surfaces must have been destroyed. Returns false,
// with a Python exception set, if there is no other usable driver.
static bool
switch_gpu_driver_after_failure(bool is_first_window, const GPUFailure failure) {
    if (is_first_window && has_untried_gpu_drivers()) {
        GPUNativeWindow display;
        native_window_for_gpu(NULL, &display);
        const char *err = load_next_gpu_driver(&display);
        if (!err) {
            log_error("%s, using the %s GPU driver instead", failure, gpu_driver_name());
            return true;
        }
        PyErr_Format(PyExc_OSError, "%s. Other GPU drivers are also not usable:\n%s", failure, err);
        return false;
    }
    PyErr_Format(PyExc_OSError, "%s. This usually happens because of old/broken GPU drivers.", failure);
    return false;
}

static PyObject *
create_os_window(PyObject UNUSED *self, PyObject *args, PyObject *kw) {
    {
        // The GPU driver may still be loading, see glfw_init()
        const char *err = wait_for_gpu_driver();
        if (err) {
            PyErr_Format(PyExc_RuntimeError, "Failed to load a GPU driver:\n%s", err);
            return NULL;
        }
        startup_timing("GPU driver loaded");
    }
    int x = INT_MIN, y = INT_MIN, window_state = WINDOW_NORMAL, disallow_override_title = 0, focus_on_show = 1;
    char *wm_class_class, *wm_class_name;
    PyObject *title, *optional_window_state = NULL, *load_programs = NULL, *get_window_size, *pre_show_callback, *optional_x = NULL, *optional_y = NULL,
                     *layer_shell_config = NULL;
    static const char *kwlist[] = {
        "get_window_size",
        "pre_show_callback",
        "title",
        "wm_class_name",
        "wm_class_class",
        "window_state",
        "load_programs",
        "x",
        "y",
        "disallow_override_title",
        "layer_shell_config",
        "focus_on_show",
        NULL};
    if (!PyArg_ParseTupleAndKeywords(
            args,
            kw,
            "OOUss|OOOOpOp",
            (char **)kwlist,
            &get_window_size,
            &pre_show_callback,
            &title,
            &wm_class_name,
            &wm_class_class,
            &optional_window_state,
            &load_programs,
            &optional_x,
            &optional_y,
            &disallow_override_title,
            &layer_shell_config,
            &focus_on_show))
        return NULL;
    const char *title_utf8 = PyUnicode_AsUTF8(title);
    if (!title_utf8) return NULL;
    GLFWLayerShellConfig *lsc = NULL, lsc_stack = {0};
    if (optional_window_state && optional_window_state != Py_None) {
        if (!PyLong_Check(optional_window_state)) {
            PyErr_SetString(PyExc_TypeError, "window_state must be an int");
            return NULL;
        }
        window_state = (int)PyLong_AsLong(optional_window_state);
    }
    if (layer_shell_config && layer_shell_config != Py_None) {
        if (!glfwIsLayerShellSupported()) {
            PyErr_SetString(PyExc_RuntimeError, "The window manager/compositor does not support the primitives needed to make panels.");
            return NULL;
        }
        lsc = &lsc_stack;
    } else {
        if (optional_x && optional_x != Py_None) {
            if (!PyLong_Check(optional_x)) {
                PyErr_SetString(PyExc_TypeError, "x must be an int");
                return NULL;
            }
            x = (int)PyLong_AsLong(optional_x);
        }
        if (optional_y && optional_y != Py_None) {
            if (!PyLong_Check(optional_y)) {
                PyErr_SetString(PyExc_TypeError, "y must be an int");
                return NULL;
            }
            y = (int)PyLong_AsLong(optional_y);
        }
        if (window_state < WINDOW_NORMAL || window_state > WINDOW_HIDDEN) window_state = WINDOW_NORMAL;
    }
    if (PyErr_Occurred()) return NULL;
    if (lsc && window_state != WINDOW_HIDDEN) window_state = WINDOW_NORMAL;

    static bool is_first_window = true;
    if (is_first_window) {
#ifndef __APPLE__
        glfwConfigureMomentumScroller(OPT(momentum_scroll), -1, -1, 0);
#endif
        glfwSetApplicationCloseCallback(application_close_requested_callback);
        glfwSetCurrentSelectionCallback(get_current_selection);
        glfwSetHasCurrentSelectionCallback(has_current_selection);
        glfwSetIMECursorPositionCallback(get_ime_cursor_position);
        glfwSetIMETextAroundCursorCallback(get_ime_text_around_cursor);
        glfwSetSystemColorThemeChangeCallback(on_system_color_scheme_change);
        glfwSetClipboardLostCallback(on_clipboard_lost);
#ifdef __APPLE__
        cocoa_set_activation_policy(OPT(macos_hide_from_tasks) || lsc != NULL);
        glfwSetApplicationShouldHandleReopen(on_application_reopen);
        glfwSetApplicationWillFinishLaunching(cocoa_application_lifecycle_event);
#endif
    }
    if (OPT(hide_window_decorations) & 1) glfwWindowHint(GLFW_DECORATED, false);

    const bool set_blur = OPT(background_blur) > 0 && OPT(background_opacity) < 1.f;
    glfwWindowHint(GLFW_BLUR_RADIUS, set_blur ? OPT(background_blur) : 0);
#ifdef __APPLE__
    glfwWindowHint(GLFW_COCOA_COLOR_SPACE, OPT(macos_colorspace));
#else
    glfwWindowHintString(GLFW_X11_INSTANCE_NAME, wm_class_name);
    glfwWindowHintString(GLFW_X11_CLASS_NAME, wm_class_class);
    glfwWindowHintString(GLFW_WAYLAND_APP_ID, wm_class_class);
    // wm_class_name defaults to wm_class_class when not specified, only set the tag when it was specified
    glfwWindowHintString(GLFW_WAYLAND_WINDOW_TAG, strcmp(wm_class_name, wm_class_class) == 0 ? "" : wm_class_name);
#endif

    if (global_state.num_os_windows >= MAX_CHILDREN) {
        PyErr_SetString(PyExc_ValueError, "Too many windows");
        return NULL;
    }
    bool want_semi_transparent = (1.0 - OPT(background_opacity) >= 0.01) || OPT(dynamic_background_opacity);
    glfwWindowHint(GLFW_TRANSPARENT_FRAMEBUFFER, want_semi_transparent);
    const GPUSurfaceConfig surface_config = gpu_surface_config(want_semi_transparent);
#ifndef __APPLE__
    if (!global_state.is_wayland) {
        // The GPU driver may need the X11 window to use a particular visual
        GPUNativeWindow display;
        native_window_for_gpu(NULL, &display);
        uint64_t visual_id = 0;
        if (!gpu_choose_native_visual(&display, &surface_config, &visual_id)) {
            GPUFailure failure;
            describe_gpu_failure(failure, "choose an X11 visual for the window");
            if (switch_gpu_driver_after_failure(is_first_window, failure)) return create_os_window(self, args, kw);
            return NULL;
        }
        glfwWindowHint(GLFW_X11_VISUAL_ID, (int)visual_id);
    }
#endif
    uint32_t bgcolor = OPT(background);
    uint32_t bgalpha = (uint32_t)((MAX(0.f, MIN((OPT(background_opacity) * 255), 255.f))));
    glfwWindowHint(GLFW_WAYLAND_BGCOLOR, ((bgalpha & 0xff) << 24) | bgcolor);
    // The DPI is needed before the window is created to calculate its size, to
    // avoid the need to set the window size after creation, which causes a
    // resize event and all the associated processing. On Wayland start with
    // the window visible unless a hidden window is requested.
    glfwWindowHint(GLFW_VISIBLE, window_state != WINDOW_HIDDEN && global_state.is_wayland);
    float xscale, yscale;
    double xdpi, ydpi;
    if (global_state.is_wayland) {
        // Cannot use temp window on Wayland as scale is only sent by compositor after window is displayed.
        // For the first window, query the xdg-output fractional scale of the primary monitor directly;
        // this blocks until the compositor has sent size information so we get the true fractional scale
        // before creating any window.
#define QUERY_MONITOR                                                           \
    debug_rendering("Querying Wayland compositor for current monitor scale\n"); \
    double fscale = glfwGetWaylandCurrentMonitorFractionalScale();              \
    debug_rendering("Current monitor scale reported as: %.5f\n", fscale);       \
    xscale = yscale = (float)fscale;                                            \
    dpi_from_scale(xscale, yscale, &xdpi, &ydpi);

        if (is_first_window && glfwGetWaylandCurrentMonitorFractionalScale) {
            QUERY_MONITOR
        } else {
            bool found_window = false;
            get_window_content_scale(NULL, &xscale, &yscale, &xdpi, &ydpi);
            for (unsigned i = 0; i < global_state.num_os_windows; i++) {
                OSWindow *osw = global_state.os_windows + i;
                if (osw->handle && glfwGetWindowAttrib(osw->handle, GLFW_FOCUSED)) {
                    get_window_content_scale(osw->handle, &xscale, &yscale, &xdpi, &ydpi);
                    found_window = false;
                    break;
                }
            }
            if (!found_window) {
                // no focused window use monitor of last focused window
                QUERY_MONITOR
            }
#undef QUERY_MONITOR
        }
    } else {
        // On X11 the scale is the same for all monitors. On macOS new windows
        // are placed on the primary monitor, if the window ends up on a
        // monitor with a different scale, the fonts are reloaded below.
        // Creating a temporary window to get the scale is slow, particularly on
        // macOS where destroying it alone takes ~10ms.
        get_window_content_scale(NULL, &xscale, &yscale, &xdpi, &ydpi);
    }
    FONTS_DATA_HANDLE fonts_data = load_fonts_data(OPT(font_size), xdpi, ydpi);
    startup_timing("Fonts loaded");
    PyObject *ret = PyObject_CallFunction(
        get_window_size,
        "IIddff",
        fonts_data->fcm.cell_width,
        fonts_data->fcm.cell_height,
        fonts_data->logical_dpi_x,
        fonts_data->logical_dpi_y,
        xscale,
        yscale);
    if (ret == NULL) return NULL;
    int width = PyLong_AsLong(PyTuple_GET_ITEM(ret, 0)), height = PyLong_AsLong(PyTuple_GET_ITEM(ret, 1));
    Py_CLEAR(ret);
    if (lsc) {
        if (!layer_shell_config_from_python(layer_shell_config, lsc)) return NULL;
        lsc->expected.xscale = xscale;
        lsc->expected.yscale = yscale;
    }
    // On Wayland the true (fractional) scale is only known after the surface
    // exists. Register a hook so the window is mapped at the correct cell-based
    // size once the compositor reveals the scale, rather than being resized
    // afterwards (which loses to the compositor's authoritative configure).
    if (global_state.is_wayland && glfwWaylandSetInitialWindowSizeCallback) {
        glfwWaylandSetInitialWindowSizeCallback(wayland_initial_size_callback);
        initial_window_size_py_callback = get_window_size;
    }
    glfwGetError(NULL); // clear any stale error
    // Window hints persist across window creation, so always set this one
    glfwWindowHint(GLFW_FOCUS_ON_SHOW, focus_on_show != 0);
    GLFWwindow *glfw_window = glfwCreateWindow(width, height, title_utf8, NULL, lsc);
    initial_window_size_py_callback = NULL;
    if (glfw_window == NULL) {
        set_window_creation_error(lsc != NULL);
        return NULL;
    }
    // Set titlebar-only mode before the window becomes visible
    if (global_state.is_wayland && (OPT(hide_window_decorations) & 2) && glfwWaylandSetTitlebarHidden) { glfwWaylandSetTitlebarHidden(glfw_window, true); }
    gpu_surface_t gpu_surface;
    {
        GPUNativeWindow native;
        native_window_for_gpu(glfw_window, &native);
        int fw = 0, fh = 0;
        glfwGetFramebufferSize(glfw_window, &fw, &fh);
        gpu_surface = gpu_surface_create(&native, &surface_config, (uint32_t)MAX(1, fw), (uint32_t)MAX(1, fh));
        if (!gpu_surface || !gpu_make_surface_current(gpu_surface)) {
            GPUFailure failure;
            describe_gpu_failure(failure, "create a GPU surface for the window");
            if (gpu_surface) gpu_surface_destroy(gpu_surface);
            glfwDestroyWindow(glfw_window);
            if (switch_gpu_driver_after_failure(is_first_window, failure)) return create_os_window(self, args, kw);
            return NULL;
        }
    }
    if (is_first_window && !initialize_gpu()) {
        GPUFailure failure;
        describe_gpu_failure(failure, "initialize the GPU");
        gpu_surface_destroy(gpu_surface);
        glfwDestroyWindow(glfw_window);
        if (switch_gpu_driver_after_failure(is_first_window, failure)) return create_os_window(self, args, kw);
        return NULL;
    }
    glfwSetNativeSurfaceChangedCallback(glfw_window, native_surface_changed_callback);
    bool is_semi_transparent = glfwGetWindowAttrib(glfw_window, GLFW_TRANSPARENT_FRAMEBUFFER);
    // blank the window once so that there is no initial flash of color
    // changing, in case the background color is not black
    blank_canvas(is_semi_transparent ? OPT(background_opacity) : 1.0f, OPT(background), true);
    apply_swap_interval(gpu_surface, -1);
    // On Wayland the initial swap is allowed only after the first XDG configure event
    if (glfwAreSwapsAllowed(glfw_window)) {
        gpu_surface_present(gpu_surface);
        glfwWindowContentsPresented(glfw_window);
    }
    glfwSetInputMode(glfw_window, GLFW_LOCK_KEY_MODS, true);
    PyObject *pret = PyObject_CallFunction(pre_show_callback, "N", native_window_handle(glfw_window));
    if (pret == NULL) return NULL;
    Py_DECREF(pret);
    // Ignore positions that are not on any monitor, for example, because the monitor was disconnected
    const bool use_position = x != INT_MIN && y != INT_MIN && is_visible_on_a_monitor(x, y, width, height);
    if (use_position) glfwSetWindowPos(glfw_window, x, y);
    if (!global_state.is_apple && !global_state.is_wayland && window_state != WINDOW_HIDDEN) {
        glfwShowWindow(glfw_window, false);
        // Some window managers, such as i3, ignore the StaticGravity of a window that is not yet mapped
        // and place their frame at the position, so ask again now that the window is mapped.
        if (use_position) glfwSetWindowPos(glfw_window, x, y);
    }
    if (global_state.is_wayland || global_state.is_apple) {
        float n_xscale, n_yscale;
        double n_xdpi, n_ydpi;
        get_window_content_scale(glfw_window, &n_xscale, &n_yscale, &n_xdpi, &n_ydpi);
        if (n_xdpi != xdpi || n_ydpi != ydpi || lsc) {
            // this can happen if the window is moved by the OS to a different monitor when shown or with fractional scales on Wayland
            // it can also happen with layer shell windows if the callback is
            // called before the window is fully created
            xdpi = n_xdpi;
            ydpi = n_ydpi;
            fonts_data = load_fonts_data(OPT(font_size), xdpi, ydpi);
        }
    }
    if (is_first_window) {
        PyObject *ret = PyObject_CallNoArgs(load_programs);
        if (ret == NULL) return NULL;
        Py_DECREF(ret);
        startup_timing("Shaders loaded");
        get_platform_dependent_config_values(glfw_window);
        if (!global_state.supports_framebuffer_srgb) {
            log_error("The OpenGL drivers dont support GL_FRAMEBUFFER_SRGB this will cause a small rendering performance penalty");
        }
        is_first_window = false;
    }
    bind_shader_globals_to_current_context();
    OSWindow *w = add_os_window();
    w->handle = glfw_window;
    w->gpu_surface = gpu_surface;
    w->disallow_title_changes = disallow_override_title;
    // A fixed title is never synced from the active window, so store it here
    if (disallow_override_title) w->window_title = Py_NewRef(title);
    if (lsc != NULL) {
        w->is_layer_shell = true;
        w->hide_on_focus_loss = lsc->hide_on_focus_loss;
    }
    update_os_window_references();
    w->fonts_data = fonts_data;
    w->shown_once = true;
    // A window shown without focus must not become the last focused window, as
    // that is used to find the active window when kitty is not focused. It is
    // added after all other windows so it loses ties for the lowest value, as
    // all lookups of the last focused window prefer the earliest window on ties.
    w->last_focused_counter = focus_on_show ? ++focus_counter : 1;
    os_window_update_size_increments(w);
#ifdef __APPLE__
    if (OPT(macos_option_as_alt)) glfwSetCocoaTextInputFilter(glfw_window, filter_option);
    glfwSetCocoaToggleFullscreenIntercept(glfw_window, intercept_cocoa_fullscreen);
    glfwSetCocoaFullscreenChangedCallback(glfw_window, cocoa_fullscreen_changed);
    glfwCocoaSetWindowResizeCallback(glfw_window, cocoa_os_window_resized);
#endif
    send_prerendered_sprites_for_window(w);
    if (logo.pixels && logo.width && logo.height && (!lsc || !global_state.is_wayland)) glfwSetWindowIcon(glfw_window, 1, &logo);
    set_glfw_mouse_pointer_shape_in_window(glfw_window, OPT(default_pointer_shape));
    update_os_window_viewport(w, false);
    glfwSetWindowPosCallback(glfw_window, window_pos_callback);
    schedule_windowed_position_check(w);
    // missing size callback
    glfwSetWindowCloseCallback(glfw_window, window_close_callback);
    glfwSetWindowRefreshCallback(glfw_window, refresh_callback);
    glfwSetWindowFocusCallback(glfw_window, window_focus_callback);
    glfwSetWindowOcclusionCallback(glfw_window, window_occlusion_callback);
    glfwSetWindowIconifyCallback(glfw_window, window_iconify_callback);
    // missing maximize/restore callback
    glfwSetFramebufferSizeCallback(glfw_window, framebuffer_size_callback);
    glfwSetLiveResizeCallback(glfw_window, live_resize_callback);
    glfwSetWindowContentScaleCallback(glfw_window, dpi_change_callback);
    glfwSetMouseButtonCallback(glfw_window, mouse_button_callback);
    glfwSetCursorPosCallback(glfw_window, cursor_pos_callback);
    glfwSetCursorEnterCallback(glfw_window, cursor_enter_callback);
    glfwSetScrollCallback(glfw_window, scroll_callback);
    glfwSetTouchCallback(glfw_window, touch_callback);
    glfwSetTabletCallback(glfw_window, tablet_callback);
    glfwSetKeyboardCallback(glfw_window, key_callback);

    glfwSetDragSourceCallback(glfw_window, drag_source_callback);
    glfwSetDropEventCallback(glfw_window, drop_dest_callback);
    monotonic_t now = monotonic();
    // The initial focus in event can arrive while the window is being
    // created, before the focus callback is set, so use the actual focus
    // state, the compositor/window manager might not focus a new window at
    // all, for instance, due to focus stealing prevention. macOS does not send
    // the initial focus in event for newly created windows, so there, windows
    // that are shown with focus and can take keyboard focus are assumed to get it.
    const bool initially_focused = global_state.is_apple ? focus_on_show && window_state != WINDOW_HIDDEN && (!lsc || lsc->focus_policy == GLFW_FOCUS_EXCLUSIVE)
                                                         : glfwGetWindowAttrib(glfw_window, GLFW_FOCUSED) != 0;
    if (initially_focused) {
        // The window manager can focus a window shown without focus anyway
        if (!focus_on_show) w->last_focused_counter = ++focus_counter;
        for (size_t i = 0; i < global_state.num_os_windows; i++) {
            OSWindow *q = global_state.os_windows + i;
            q->is_focused = q == w ? true : false;
        }
        record_os_window_focus_change_for_shaders(w, true);
    }
    w->cursor_blink_zero_time = now;
    w->last_mouse_activity_at = now;
    w->mouse_activate_deadline = -1;
    w->mouse_show_threshold = 0;
    w->background_opacity.supports_transparency = is_semi_transparent;
    if (want_semi_transparent && !w->background_opacity.supports_transparency) {
        static bool warned = false;
        if (!warned) {
            log_error("Failed to enable transparency. This happens when your desktop environment does not support compositing.");
            warned = true;
        }
    }
    init_window_chrome_state(&w->last_window_chrome, OPT(background), effective_os_window_alpha(w));
    if (w->is_layer_shell) {
        if (global_state.is_apple) set_layer_shell_config_for(w, lsc);
    } else apply_window_chrome_state(w->handle, w->last_window_chrome, width, height, global_state.is_apple ? OPT(hide_window_decorations) != 0 : false);
#ifdef __APPLE__
    if (!w->is_layer_shell) glfwCocoaSetWindowLevel(w->handle, OPT(macos_ns_window_layer));
#endif
    // Update window state
    // We do not call glfwWindowHint to set GLFW_MAXIMIZED before the window is created.
    // That would cause the window to be set to maximize immediately after creation and use the wrong initial size when restored.
    if (window_state != WINDOW_NORMAL) change_state_for_os_window(w, window_state);
#ifdef __APPLE__
    // macOS: Show the window after it is ready
    if (window_state != WINDOW_HIDDEN) glfwShowWindow(glfw_window, false);
#endif
    // Not focusing on show applies only to the initial show of the window, later
    // shows, for instance, of a hidden window, must focus it
    if (!focus_on_show) glfwSetWindowAttrib(glfw_window, GLFW_FOCUS_ON_SHOW, true);
    w->redraw_count = 1;
    debug("OS Window created\n");
    return PyLong_FromUnsignedLongLong(w->id);
}

void
on_os_window_font_size_change(OSWindow *os_window, double new_sz) {
    double xdpi, ydpi;
    float xscale, yscale;
    get_os_window_content_scale(os_window, &xdpi, &ydpi, &xscale, &yscale);
    os_window->fonts_data = load_fonts_data(new_sz, xdpi, ydpi);
    os_window_update_size_increments(os_window);
    if (os_window->is_layer_shell) set_layer_shell_config_for(os_window, NULL);
}

#ifdef __APPLE__
static bool
window_in_same_cocoa_workspace(void *w, size_t *source_workspaces, size_t source_workspace_count) {
    static size_t workspaces[64];
    size_t workspace_count = cocoa_get_workspace_ids(w, workspaces, arraysz(workspaces));
    for (size_t i = 0; i < workspace_count; i++) {
        for (size_t s = 0; s < source_workspace_count; s++) {
            if (source_workspaces[s] == workspaces[i]) return true;
        }
    }
    return false;
}

static void
cocoa_focus_last_window(id_type source_window_id, size_t *source_workspaces, size_t source_workspace_count) {
    id_type highest_focus_number = 0;
    OSWindow *window_to_focus = NULL;
    for (size_t i = 0; i < global_state.num_os_windows; i++) {
        OSWindow *w = global_state.os_windows + i;
        if (w->id != source_window_id && w->handle && w->shown_once && (!window_to_focus || w->last_focused_counter > highest_focus_number) &&
            !glfwGetWindowAttrib(w->handle, GLFW_ICONIFIED) &&
            (!source_workspace_count || window_in_same_cocoa_workspace(glfwGetCocoaWindow(w->handle), source_workspaces, source_workspace_count))) {
            highest_focus_number = w->last_focused_counter;
            window_to_focus = w;
        }
    }
    if (window_to_focus) glfwFocusWindow(window_to_focus->handle);
}
#endif

void
destroy_os_window(OSWindow *w) {
#ifdef __APPLE__
    static size_t source_workspaces[64];
    size_t source_workspace_count = 0;
#endif
    if (w->handle) {
#ifdef __APPLE__
        source_workspace_count = cocoa_get_workspace_ids(glfwGetCocoaWindow(w->handle), source_workspaces, arraysz(source_workspaces));
#endif
        // Ensure mouse cursor is visible and reset to default shape, needed on macOS
        show_mouse_cursor(w->handle);
        glfwSetCursor(w->handle, NULL);
        // The GPU objects of the window must be freed while its GPU surface still exists
        release_gpu_resources_for_os_window(w);
        // The GPU surface must be destroyed before the native window it renders into
        if (w->gpu_surface) gpu_surface_destroy(w->gpu_surface);
        w->gpu_surface = GPU_NULL_HANDLE;
        glfwDestroyWindow(w->handle);
    }
    w->handle = NULL;
#ifdef __APPLE__
    // On macOS when closing a window, any other existing windows belonging to the same application do not
    // automatically get focus, so we do it manually.
    cocoa_focus_last_window(w->id, source_workspaces, source_workspace_count);
#endif
}

void
focus_os_window(OSWindow *w, bool also_raise, const char *activation_token) {
    if (w->handle) {
#ifdef __APPLE__
        if (!also_raise) cocoa_focus_window(glfwGetCocoaWindow(w->handle));
        else glfwFocusWindow(w->handle);
        (void)activation_token;
#else
        if (global_state.is_wayland && activation_token && activation_token[0] && also_raise) {
            glfwWaylandActivateWindow(w->handle, activation_token);
            return;
        }
        glfwFocusWindow(w->handle);
#endif
    }
}

// Global functions {{{
static void
error_callback(int error, const char *description) {
    log_error("[glfw error %d]: %s", error, description);
}


#ifndef __APPLE__
static PyObject *dbus_notification_callback = NULL;

static PyObject *
dbus_set_notification_callback(PyObject *self UNUSED, PyObject *callback) {
    Py_CLEAR(dbus_notification_callback);
    if (callback && callback != Py_None) {
        dbus_notification_callback = callback;
        Py_INCREF(callback);
        GLFWDBUSNotificationData d = {.timeout = -99999, .urgency = 255};
        if (!glfwDBusUserNotify) {
            PyErr_SetString(PyExc_RuntimeError, "Failed to load glfwDBusUserNotify, did you call glfw_init?");
            return NULL;
        }
        glfwDBusUserNotify(&d, NULL, NULL);
    }
    Py_RETURN_NONE;
}

#define send_dbus_notification_event_to_python(event_type, a, b)                                                                              \
    {                                                                                                                                         \
        if (dbus_notification_callback) {                                                                                                     \
            const char call_args_fmt[] = {                                                                                                    \
                's', _Generic((a), unsigned long: 'k', unsigned long long: 'K'), _Generic((b), unsigned long: 'k', const char *: 's'), '\0'}; \
            RAII_PyObject(ret, PyObject_CallFunction(dbus_notification_callback, call_args_fmt, event_type, a, b));                           \
            if (!ret) PyErr_Print();                                                                                                          \
        }                                                                                                                                     \
    }


static void
dbus_user_notification_activated(uint32_t notification_id, int type, const char *action) {
    unsigned long nid = notification_id;
    const char *stype = "activated";
    switch (type) {
        case 0: stype = "closed"; break;
        case 1: stype = "activation_token"; break;
        case -1: stype = "capabilities"; break;
    }
    send_dbus_notification_event_to_python(stype, nid, action);
}

static PyObject *dbus_session_state_callback = NULL;

static void
dbus_session_state_changed(uint32_t state) {
    if (dbus_session_state_callback) {
        RAII_PyObject(ret, PyObject_CallFunction(dbus_session_state_callback, "k", (unsigned long)state));
        if (!ret) PyErr_Print();
    }
}

static PyObject *
dbus_monitor_session_state(PyObject *self UNUSED, PyObject *callback) {
    if (!PyCallable_Check(callback)) {
        PyErr_SetString(PyExc_TypeError, "callback must be callable");
        return NULL;
    }
    if (!glfwDBusMonitorSessionState) {
        PyErr_SetString(PyExc_RuntimeError, "Failed to load glfwDBusMonitorSessionState, did you call glfw_init?");
        return NULL;
    }
    Py_CLEAR(dbus_session_state_callback);
    dbus_session_state_callback = Py_NewRef(callback);
    if (glfwDBusMonitorSessionState(dbus_session_state_changed)) Py_RETURN_TRUE;
    Py_RETURN_FALSE;
}
#endif

// Parse a sequence of (name, path, software) tuples of GPU drivers into candidates
static bool
set_gpu_drivers(PyObject *gpu_drivers, bool debug_rendering) {
    RAII_PyObject(seq, PySequence_Fast(gpu_drivers, "gpu_drivers must be a sequence of (name, path, software) tuples"));
    if (!seq) return false;
    const Py_ssize_t n = PySequence_Fast_GET_SIZE(seq);
    RAII_ALLOC(GPUDriverCandidate, items, calloc(MAX(1, n), sizeof(GPUDriverCandidate)));
    if (!items) {
        PyErr_NoMemory();
        return false;
    }
    for (Py_ssize_t i = 0; i < n; i++) {
        int software = 0;
        if (!PyArg_ParseTuple(PySequence_Fast_GET_ITEM(seq, i), "ssp", &items[i].name, &items[i].path, &software)) return false;
        items[i].software = software != 0;
    }
    if (!set_gpu_driver_candidates(items, (size_t)n, debug_rendering)) {
        PyErr_NoMemory();
        return false;
    }
    return true;
}

static PyObject *
glfw_init(PyObject UNUSED *self, PyObject *args) {
    const char *path;
    int debug_keyboard = 0, debug_rendering = 0, wayland_enable_ime = 0;
    PyObject *edge_sf, *gpu_drivers;
    if (!PyArg_ParseTuple(args, "sOO|ppp", &path, &gpu_drivers, &edge_sf, &debug_keyboard, &debug_rendering, &wayland_enable_ime)) return NULL;
    if (!PyCallable_Check(edge_sf)) {
        PyErr_SetString(PyExc_TypeError, "edge_spacing_func must be a callable");
        return NULL;
    }
    if (!set_gpu_drivers(gpu_drivers, debug_rendering != 0)) return NULL;
    Py_CLEAR(edge_spacing_func);
#ifdef __APPLE__
    cocoa_set_uncaught_exception_handler();
#endif
    // Loading and initializing glfw is slow, particularly on macOS, where it
    // is mostly spent waiting for the window server, so release the GIL to
    // allow other Python threads to run, see init_glfw() in main.py. Nothing
    // here must use Python, until the GIL is re-acquired.
    const char *err;
    bool ok = false, supports_window_occlusion = false;
    Py_BEGIN_ALLOW_THREADS;
    err = load_glfw(path);
    if (!err) {
        glfw_is_loaded = true;
        push_modifier_remap_to_glfw();
        glfwSetErrorCallback(error_callback);
        glfwInitHint(GLFW_DEBUG_KEYBOARD, debug_keyboard);
        glfwInitHint(GLFW_DEBUG_RENDERING, debug_rendering);
        OPT(debug_keyboard) = debug_keyboard != 0;
        glfwInitHint(GLFW_WAYLAND_IME, wayland_enable_ime != 0);
#ifdef __APPLE__
        glfwInitHint(GLFW_COCOA_CHDIR_RESOURCES, 0);
        glfwInitHint(GLFW_COCOA_MENUBAR, 0);
#endif
        ok = glfwInit(monotonic_start_time, &supports_window_occlusion);
    }
    Py_END_ALLOW_THREADS;
    if (err) {
        PyErr_SetString(PyExc_RuntimeError, err);
        return NULL;
    }
    if (ok) {
#ifdef __APPLE__
        glfwSetCocoaURLOpenCallback(apple_url_open_callback);
#else
        glfwSetDrawTextFunction(draw_text_callback);
        // Set only now as it calls Python
        if (glfwDBusSetUserNotificationHandler) { glfwDBusSetUserNotificationHandler(dbus_user_notification_activated); }
#endif
        get_window_dpi(NULL, &global_state.default_dpi.x, &global_state.default_dpi.y);
        edge_spacing_func = edge_sf;
        Py_INCREF(edge_spacing_func);
        // The GPU driver needs the connection to the windowing system to
        // check that it can render to windows, see connect() in gpu/api.h.
        // global_state.is_wayland is not yet set, so use the loaded glfw
        // module, which exports only the functions of its own platform.
#ifdef __APPLE__
        const GPUNativeWindow display = {.platform = GPU_PLATFORM_COCOA};
#else
        void *wl_display = glfwGetWaylandDisplay ? glfwGetWaylandDisplay() : NULL;
        // On X11, render frames need the Present extension, see glfwX11RequestFrameEvent()
        if (!wl_display && glfwX11SupportsFrameEvents && glfwX11SupportsFrameEvents()) global_state.has_render_frames = true;
        const GPUNativeWindow display = wl_display ? (GPUNativeWindow){.platform = GPU_PLATFORM_WAYLAND, .display = wl_display}
                                                   : (GPUNativeWindow){.platform = GPU_PLATFORM_X11, .display = glfwGetX11Display(), .screen = -1};
#endif
        // On Wayland, load the driver in a thread, as it is slow, it is waited
        // for when the first window is created, see wait_for_gpu_driver().
        // libwayland supports using the connection from multiple threads, X11
        // connections are not thread safe unless XInitThreads() is called.
        if (display.platform == GPU_PLATFORM_WAYLAND) err = load_next_gpu_driver_async(&display);
        else {
            Py_BEGIN_ALLOW_THREADS;
            err = load_next_gpu_driver(&display);
            Py_END_ALLOW_THREADS;
        }
        if (err) {
            PyErr_Format(PyExc_RuntimeError, "Failed to load a GPU driver:\n%s", err);
            return NULL;
        }
    }
    return Py_BuildValue("OO", ok ? Py_True : Py_False, supports_window_occlusion ? Py_True : Py_False);
}

static PyObject *
glfw_terminate(PYNOARG) {
    // The GPU driver may still be loading, it uses the connection to the
    // windowing system, which is closed below. Failures are irrelevant here.
    wait_for_gpu_driver();
    cleanup_shader_resources_on_terminate();
    // Must be done before glfwTerminate() closes the connection to the windowing system
    if (gpu_driver.driver) gpu_release_native_resources();
    for (size_t i = 0; i < arraysz(cursors); i++) {
        if (cursors[i].is_custom && cursors[i].glfw) {
            glfwDestroyCursor(cursors[i].glfw);
            cursors[i] = (mouse_cursor){0};
        }
    }
    glfwTerminate();
    Py_CLEAR(edge_spacing_func);
    Py_RETURN_NONE;
}

static PyObject *
glfw_wayland_inject_init(PyObject UNUSED *self, PyObject *args) {
    const char *path, *wayland_display;
    if (!PyArg_ParseTuple(args, "ss", &path, &wayland_display)) return NULL;
    if (setenv("WAYLAND_DISPLAY", wayland_display, 1) != 0) {
        PyErr_SetFromErrno(PyExc_OSError);
        return NULL;
    }
    const char *err = load_glfw(path);
    if (err) {
        PyErr_SetString(PyExc_RuntimeError, err);
        return NULL;
    }
    bool supports_window_occlusion = false;
    if (!glfwInit((monotonic_t)0, &supports_window_occlusion)) {
        PyErr_SetString(PyExc_RuntimeError, "glfwInit failed for wayland input injection");
        return NULL;
    }
    if (glfwWaylandCreateVirtualDevices && !glfwWaylandCreateVirtualDevices()) {
        PyErr_SetString(PyExc_RuntimeError, "failed to create virtual pointer/keyboard devices");
        return NULL;
    }
    Py_RETURN_NONE;
}

static PyObject *
glfw_wayland_inject_terminate(PYNOARG) {
    glfwTerminate();
    Py_RETURN_NONE;
}

static PyObject *
glfw_wayland_inject_mouse_motion_absolute(PyObject UNUSED *self, PyObject *args) {
    unsigned int x, y, x_extent, y_extent;
    if (!PyArg_ParseTuple(args, "IIII", &x, &y, &x_extent, &y_extent)) return NULL;
    if (glfwWaylandInjectMouseMotionAbsolute) glfwWaylandInjectMouseMotionAbsolute(x, y, x_extent, y_extent);
    Py_RETURN_NONE;
}

static PyObject *
glfw_wayland_inject_mouse_button(PyObject UNUSED *self, PyObject *args) {
    int button, action;
    if (!PyArg_ParseTuple(args, "ii", &button, &action)) return NULL;
    if (glfwWaylandInjectMouseButton) glfwWaylandInjectMouseButton(button, action);
    Py_RETURN_NONE;
}

static PyObject *
glfw_wayland_inject_key(PyObject UNUSED *self, PyObject *args) {
    int key, action, mods = 0;
    if (!PyArg_ParseTuple(args, "ii|i", &key, &action, &mods)) return NULL;
    if (glfwWaylandInjectKey) glfwWaylandInjectKey(key, action, mods);
    Py_RETURN_NONE;
}

static PyObject *
get_physical_dpi(GLFWmonitor *m) {
    int width = 0, height = 0;
    glfwGetMonitorPhysicalSize(m, &width, &height);
    if (width == 0 || height == 0) {
        PyErr_SetString(PyExc_ValueError, "Failed to get primary monitor size");
        return NULL;
    }
    const GLFWvidmode *vm = glfwGetVideoMode(m);
    if (vm == NULL) {
        PyErr_SetString(PyExc_ValueError, "Failed to get video mode for monitor");
        return NULL;
    }
    float dpix = (float)(vm->width / (width / 25.4));
    float dpiy = (float)(vm->height / (height / 25.4));
    return Py_BuildValue("ff", dpix, dpiy);
}

static PyObject *
glfw_get_physical_dpi(PYNOARG) {
    GLFWmonitor *m = glfwGetPrimaryMonitor();
    if (m == NULL) {
        PyErr_SetString(PyExc_ValueError, "Failed to get primary monitor");
        return NULL;
    }
    return get_physical_dpi(m);
}

static PyObject *
glfw_get_system_color_theme(PyObject UNUSED *self, PyObject *args) {
    int query_if_unintialized = 1;
    if (!PyArg_ParseTuple(args, "|p", &query_if_unintialized)) return NULL;
    if (!glfwGetCurrentSystemColorTheme) {
        PyErr_SetString(PyExc_RuntimeError, "must initialize GFLW before calling this function");
        return NULL;
    }
    const char *which = appearance_name(glfwGetCurrentSystemColorTheme(query_if_unintialized));
    return PyUnicode_FromString(which);
}

static PyObject *
glfw_get_icon_theme_name(PyObject UNUSED *self, PyObject *args UNUSED) {
    // Returns an empty string if GLFW is not loaded or the desktop settings do
    // not specify an icon theme.
    const char *name = glfwGetIconThemeName ? glfwGetIconThemeName() : NULL;
    return PyUnicode_FromString(name ? name : "");
}

static PyObject *
glfw_get_key_name(PyObject UNUSED *self, PyObject *args) {
    int key, native_key;
    if (!PyArg_ParseTuple(args, "ii", &key, &native_key)) return NULL;
    if (key) {
        switch (key) {
            /* start glfw functional key names (auto generated by gen-key-constants.py do not edit) */
            case GLFW_FKEY_ESCAPE: return PyUnicode_FromString("escape");
            case GLFW_FKEY_ENTER: return PyUnicode_FromString("enter");
            case GLFW_FKEY_TAB: return PyUnicode_FromString("tab");
            case GLFW_FKEY_BACKSPACE: return PyUnicode_FromString("backspace");
            case GLFW_FKEY_INSERT: return PyUnicode_FromString("insert");
            case GLFW_FKEY_DELETE: return PyUnicode_FromString("delete");
            case GLFW_FKEY_LEFT: return PyUnicode_FromString("left");
            case GLFW_FKEY_RIGHT: return PyUnicode_FromString("right");
            case GLFW_FKEY_UP: return PyUnicode_FromString("up");
            case GLFW_FKEY_DOWN: return PyUnicode_FromString("down");
            case GLFW_FKEY_PAGE_UP: return PyUnicode_FromString("page_up");
            case GLFW_FKEY_PAGE_DOWN: return PyUnicode_FromString("page_down");
            case GLFW_FKEY_HOME: return PyUnicode_FromString("home");
            case GLFW_FKEY_END: return PyUnicode_FromString("end");
            case GLFW_FKEY_CAPS_LOCK: return PyUnicode_FromString("caps_lock");
            case GLFW_FKEY_SCROLL_LOCK: return PyUnicode_FromString("scroll_lock");
            case GLFW_FKEY_NUM_LOCK: return PyUnicode_FromString("num_lock");
            case GLFW_FKEY_PRINT_SCREEN: return PyUnicode_FromString("print_screen");
            case GLFW_FKEY_PAUSE: return PyUnicode_FromString("pause");
            case GLFW_FKEY_MENU: return PyUnicode_FromString("menu");
            case GLFW_FKEY_F1: return PyUnicode_FromString("f1");
            case GLFW_FKEY_F2: return PyUnicode_FromString("f2");
            case GLFW_FKEY_F3: return PyUnicode_FromString("f3");
            case GLFW_FKEY_F4: return PyUnicode_FromString("f4");
            case GLFW_FKEY_F5: return PyUnicode_FromString("f5");
            case GLFW_FKEY_F6: return PyUnicode_FromString("f6");
            case GLFW_FKEY_F7: return PyUnicode_FromString("f7");
            case GLFW_FKEY_F8: return PyUnicode_FromString("f8");
            case GLFW_FKEY_F9: return PyUnicode_FromString("f9");
            case GLFW_FKEY_F10: return PyUnicode_FromString("f10");
            case GLFW_FKEY_F11: return PyUnicode_FromString("f11");
            case GLFW_FKEY_F12: return PyUnicode_FromString("f12");
            case GLFW_FKEY_F13: return PyUnicode_FromString("f13");
            case GLFW_FKEY_F14: return PyUnicode_FromString("f14");
            case GLFW_FKEY_F15: return PyUnicode_FromString("f15");
            case GLFW_FKEY_F16: return PyUnicode_FromString("f16");
            case GLFW_FKEY_F17: return PyUnicode_FromString("f17");
            case GLFW_FKEY_F18: return PyUnicode_FromString("f18");
            case GLFW_FKEY_F19: return PyUnicode_FromString("f19");
            case GLFW_FKEY_F20: return PyUnicode_FromString("f20");
            case GLFW_FKEY_F21: return PyUnicode_FromString("f21");
            case GLFW_FKEY_F22: return PyUnicode_FromString("f22");
            case GLFW_FKEY_F23: return PyUnicode_FromString("f23");
            case GLFW_FKEY_F24: return PyUnicode_FromString("f24");
            case GLFW_FKEY_F25: return PyUnicode_FromString("f25");
            case GLFW_FKEY_F26: return PyUnicode_FromString("f26");
            case GLFW_FKEY_F27: return PyUnicode_FromString("f27");
            case GLFW_FKEY_F28: return PyUnicode_FromString("f28");
            case GLFW_FKEY_F29: return PyUnicode_FromString("f29");
            case GLFW_FKEY_F30: return PyUnicode_FromString("f30");
            case GLFW_FKEY_F31: return PyUnicode_FromString("f31");
            case GLFW_FKEY_F32: return PyUnicode_FromString("f32");
            case GLFW_FKEY_F33: return PyUnicode_FromString("f33");
            case GLFW_FKEY_F34: return PyUnicode_FromString("f34");
            case GLFW_FKEY_F35: return PyUnicode_FromString("f35");
            case GLFW_FKEY_KP_0: return PyUnicode_FromString("kp_0");
            case GLFW_FKEY_KP_1: return PyUnicode_FromString("kp_1");
            case GLFW_FKEY_KP_2: return PyUnicode_FromString("kp_2");
            case GLFW_FKEY_KP_3: return PyUnicode_FromString("kp_3");
            case GLFW_FKEY_KP_4: return PyUnicode_FromString("kp_4");
            case GLFW_FKEY_KP_5: return PyUnicode_FromString("kp_5");
            case GLFW_FKEY_KP_6: return PyUnicode_FromString("kp_6");
            case GLFW_FKEY_KP_7: return PyUnicode_FromString("kp_7");
            case GLFW_FKEY_KP_8: return PyUnicode_FromString("kp_8");
            case GLFW_FKEY_KP_9: return PyUnicode_FromString("kp_9");
            case GLFW_FKEY_KP_DECIMAL: return PyUnicode_FromString("kp_decimal");
            case GLFW_FKEY_KP_DIVIDE: return PyUnicode_FromString("kp_divide");
            case GLFW_FKEY_KP_MULTIPLY: return PyUnicode_FromString("kp_multiply");
            case GLFW_FKEY_KP_SUBTRACT: return PyUnicode_FromString("kp_subtract");
            case GLFW_FKEY_KP_ADD: return PyUnicode_FromString("kp_add");
            case GLFW_FKEY_KP_ENTER: return PyUnicode_FromString("kp_enter");
            case GLFW_FKEY_KP_EQUAL: return PyUnicode_FromString("kp_equal");
            case GLFW_FKEY_KP_SEPARATOR: return PyUnicode_FromString("kp_separator");
            case GLFW_FKEY_KP_LEFT: return PyUnicode_FromString("kp_left");
            case GLFW_FKEY_KP_RIGHT: return PyUnicode_FromString("kp_right");
            case GLFW_FKEY_KP_UP: return PyUnicode_FromString("kp_up");
            case GLFW_FKEY_KP_DOWN: return PyUnicode_FromString("kp_down");
            case GLFW_FKEY_KP_PAGE_UP: return PyUnicode_FromString("kp_page_up");
            case GLFW_FKEY_KP_PAGE_DOWN: return PyUnicode_FromString("kp_page_down");
            case GLFW_FKEY_KP_HOME: return PyUnicode_FromString("kp_home");
            case GLFW_FKEY_KP_END: return PyUnicode_FromString("kp_end");
            case GLFW_FKEY_KP_INSERT: return PyUnicode_FromString("kp_insert");
            case GLFW_FKEY_KP_DELETE: return PyUnicode_FromString("kp_delete");
            case GLFW_FKEY_KP_BEGIN: return PyUnicode_FromString("kp_begin");
            case GLFW_FKEY_MEDIA_PLAY: return PyUnicode_FromString("media_play");
            case GLFW_FKEY_MEDIA_PAUSE: return PyUnicode_FromString("media_pause");
            case GLFW_FKEY_MEDIA_PLAY_PAUSE: return PyUnicode_FromString("media_play_pause");
            case GLFW_FKEY_MEDIA_REVERSE: return PyUnicode_FromString("media_reverse");
            case GLFW_FKEY_MEDIA_STOP: return PyUnicode_FromString("media_stop");
            case GLFW_FKEY_MEDIA_FAST_FORWARD: return PyUnicode_FromString("media_fast_forward");
            case GLFW_FKEY_MEDIA_REWIND: return PyUnicode_FromString("media_rewind");
            case GLFW_FKEY_MEDIA_TRACK_NEXT: return PyUnicode_FromString("media_track_next");
            case GLFW_FKEY_MEDIA_TRACK_PREVIOUS: return PyUnicode_FromString("media_track_previous");
            case GLFW_FKEY_MEDIA_RECORD: return PyUnicode_FromString("media_record");
            case GLFW_FKEY_LOWER_VOLUME: return PyUnicode_FromString("lower_volume");
            case GLFW_FKEY_RAISE_VOLUME: return PyUnicode_FromString("raise_volume");
            case GLFW_FKEY_MUTE_VOLUME: return PyUnicode_FromString("mute_volume");
            case GLFW_FKEY_LEFT_SHIFT: return PyUnicode_FromString("left_shift");
            case GLFW_FKEY_LEFT_CONTROL: return PyUnicode_FromString("left_control");
            case GLFW_FKEY_LEFT_ALT: return PyUnicode_FromString("left_alt");
            case GLFW_FKEY_LEFT_SUPER: return PyUnicode_FromString("left_super");
            case GLFW_FKEY_LEFT_HYPER: return PyUnicode_FromString("left_hyper");
            case GLFW_FKEY_LEFT_META: return PyUnicode_FromString("left_meta");
            case GLFW_FKEY_RIGHT_SHIFT: return PyUnicode_FromString("right_shift");
            case GLFW_FKEY_RIGHT_CONTROL: return PyUnicode_FromString("right_control");
            case GLFW_FKEY_RIGHT_ALT: return PyUnicode_FromString("right_alt");
            case GLFW_FKEY_RIGHT_SUPER: return PyUnicode_FromString("right_super");
            case GLFW_FKEY_RIGHT_HYPER: return PyUnicode_FromString("right_hyper");
            case GLFW_FKEY_RIGHT_META: return PyUnicode_FromString("right_meta");
            case GLFW_FKEY_ISO_LEVEL3_SHIFT: return PyUnicode_FromString("iso_level3_shift");
            case GLFW_FKEY_ISO_LEVEL5_SHIFT:
                return PyUnicode_FromString("iso_level5_shift");
                /* end glfw functional key names */
        }
        char buf[8] = {0};
        encode_utf8(key, buf);
        return PyUnicode_FromString(buf);
    }
    if (!glfwGetKeyName) { return PyUnicode_FromFormat("0x%x", native_key); }
    return Py_BuildValue("z", glfwGetKeyName(key, native_key));
}


static PyObject *
glfw_window_hint(PyObject UNUSED *self, PyObject *args) {
    int key, val;
    if (!PyArg_ParseTuple(args, "ii", &key, &val)) return NULL;
    glfwWindowHint(key, val);
    Py_RETURN_NONE;
}


// }}}

static PyObject *
toggle_secure_input(PYNOARG) {
#ifdef __APPLE__
    cocoa_toggle_secure_keyboard_entry();
#endif
    Py_RETURN_NONE;
}

static PyObject *
macos_cycle_through_os_windows(PyObject *self UNUSED, PyObject *backwards) {
#ifdef __APPLE__
    glfwCocoaCycleThroughOSWindows(PyObject_IsTrue(backwards));
#else
    (void)backwards;
#endif
    Py_RETURN_NONE;
}


static PyObject *
cocoa_hide_app(PYNOARG) {
#ifdef __APPLE__
    cocoa_hide();
#endif
    Py_RETURN_NONE;
}

static PyObject *
cocoa_hide_other_apps(PYNOARG) {
#ifdef __APPLE__
    cocoa_hide_others();
#endif
    Py_RETURN_NONE;
}

static void
ring_audio_bell(OSWindow *w) {
    static monotonic_t last_bell_at = -1;
    monotonic_t now = monotonic();
    if (last_bell_at >= 0 && now - last_bell_at <= ms_to_monotonic_t(100ll)) return;
    last_bell_at = now;
#ifdef __APPLE__
    (void)w;
    cocoa_system_beep(OPT(bell_path));
#else
    if (OPT(bell_path)) play_canberra_sound(OPT(bell_path), "kitty bell", true, "event", OPT(bell_theme));
    else {
        if (!global_state.is_wayland || !glfwWaylandBeep(w ? w->handle : NULL)) play_canberra_sound("bell", "kitty bell", false, "event", OPT(bell_theme));
    }
#endif
}

static PyObject *
ring_bell(PyObject *self UNUSED, PyObject *args) {
    unsigned long long os_window_id = 0;
    if (!PyArg_ParseTuple(args, "|K", &os_window_id)) return NULL;
    OSWindow *w = os_window_for_id(os_window_id);
    ring_audio_bell(w);
    Py_RETURN_NONE;
}

static PyObject *
request_attention(PyObject *self UNUSED, PyObject *args) {
    unsigned long long os_window_id;
    if (!PyArg_ParseTuple(args, "K", &os_window_id)) return NULL;
    OSWindow *w = os_window_for_id(os_window_id);
    if (w && w->handle) glfwRequestWindowAttention(w->handle);
    Py_RETURN_NONE;
}

static PyObject *
cancel_bell_attention(PyObject *self UNUSED, PyObject *os_window_id) {
    id_type id = PyLong_AsUnsignedLongLong(os_window_id);
    if (PyErr_Occurred()) return NULL;
    cancel_os_window_bell_attention(os_window_for_id(id));
    Py_RETURN_NONE;
}


static PyObject *
get_content_scale_for_window(PYNOARG) {
    OSWindow *w = global_state.callback_os_window ? global_state.callback_os_window : global_state.os_windows;
    float xscale, yscale;
    glfwGetWindowContentScale(w->handle, &xscale, &yscale);
    return Py_BuildValue("ff", xscale, yscale);
}

static void
activation_token_callback(GLFWwindow *window UNUSED, const char *token, void *data) {
    if (!token || !token[0]) {
        token = "";
        // Programs can request tokens via OSC 5524, so do not flood the log
        static bool logged = false;
        if (!logged) {
            logged = true;
            log_error("Wayland: Did not get activation token from compositor. Use a better compositor.");
        }
    }
    // Tokens should be UTF-8, but the compositor might not ensure it
    RAII_PyObject(pytoken, PyUnicode_DecodeUTF8(token, strlen(token), "replace"));
    PyObject *ret = pytoken ? PyObject_CallFunctionObjArgs(data, pytoken, NULL) : NULL;
    if (ret == NULL) PyErr_Print();
    else Py_DECREF(ret);
    Py_CLEAR(data);
}

void
run_with_activation_token_in_os_window(OSWindow *w, PyObject *callback) {
    if (global_state.is_wayland) {
        Py_INCREF(callback);
        glfwWaylandRunWithActivationToken(w->handle, activation_token_callback, callback);
    }
}

static PyObject *
toggle_fullscreen(PyObject UNUSED *self, PyObject *args) {
    id_type os_window_id = 0;
    if (!PyArg_ParseTuple(args, "|K", &os_window_id)) return NULL;
    OSWindow *w = os_window_id ? os_window_for_id(os_window_id) : current_os_window();
    if (!w) Py_RETURN_NONE;
    if (toggle_fullscreen_for_os_window(w)) { Py_RETURN_TRUE; }
    Py_RETURN_FALSE;
}

static PyObject *
toggle_maximized(PyObject UNUSED *self, PyObject *args) {
    id_type os_window_id = 0;
    if (!PyArg_ParseTuple(args, "|K", &os_window_id)) return NULL;
    OSWindow *w = os_window_id ? os_window_for_id(os_window_id) : current_os_window();
    if (!w) Py_RETURN_NONE;
    if (toggle_maximized_for_os_window(w)) { Py_RETURN_TRUE; }
    Py_RETURN_FALSE;
}

static PyObject *
cocoa_minimize_os_window(PyObject UNUSED *self, PyObject *args) {
    id_type os_window_id = 0;
    if (!PyArg_ParseTuple(args, "|K", &os_window_id)) return NULL;
#ifdef __APPLE__
    OSWindow *w = os_window_id ? os_window_for_id(os_window_id) : current_os_window();
    if (!w || !w->handle || w->is_layer_shell) Py_RETURN_NONE;
    if (!glfwGetCocoaWindow) {
        PyErr_SetString(PyExc_RuntimeError, "Failed to load glfwGetCocoaWindow");
        return NULL;
    }
    void *window = glfwGetCocoaWindow(w->handle);
    if (!window) Py_RETURN_NONE;
    cocoa_minimize(window);
#else
    PyErr_SetString(PyExc_RuntimeError, "cocoa_minimize_os_window() is only supported on macOS");
    return NULL;
#endif
    Py_RETURN_NONE;
}

static PyObject *
change_os_window_state(PyObject *self UNUSED, PyObject *args) {
    int state;
    id_type wid = 0;
    if (!PyArg_ParseTuple(args, "i|K", &state, &wid)) return NULL;
    OSWindow *w = wid ? os_window_for_id(wid) : current_os_window();
    if (!w || !w->handle) Py_RETURN_NONE;
    if (state < WINDOW_NORMAL || state > WINDOW_MINIMIZED) {
        PyErr_SetString(PyExc_ValueError, "Unknown window state");
        return NULL;
    }
    change_state_for_os_window(w, state);
    Py_RETURN_NONE;
}

static void
monitor_geometry(GLFWmonitor *monitor, int *x, int *y, int *width, int *height) {
    *x = 0;
    *y = 0;
    glfwGetMonitorPos(monitor, x, y);
    // mode can be NULL if the monitor has been disconnected
    const GLFWvidmode *mode = glfwGetVideoMode(monitor);
    *width = mode ? mode->width : 0;
    *height = mode ? mode->height : 0;
}

static bool
monitor_containing(int px, int py, int *x, int *y, int *width, int *height) {
    int count = 0;
    GLFWmonitor **monitors = glfwGetMonitors(&count);
    for (int i = 0; monitors && i < count; i++) {
        monitor_geometry(monitors[i], x, y, width, height);
        if (*x <= px && px < *x + *width && *y <= py && py < *y + *height) return true;
    }
    return false;
}

// A fullscreen OS window can be moved to another monitor, in which case move the
// position it had before being made fullscreen to the same place on that monitor
static void
move_to_monitor_of_fullscreen_window(OSWindow *w, int *x, int *y) {
    int cx = 0, cy = 0, cw = 0, ch = 0;
    glfwGetWindowPos(w->handle, &cx, &cy);
    glfwGetWindowSize(w->handle, &cw, &ch);
    const int bw = w->windowed_size.w, bh = w->windowed_size.h;
    int fx, fy, fwidth, fheight, tx, ty, twidth, theight;
    if (!monitor_containing(*x + bw / 2, *y + bh / 2, &fx, &fy, &fwidth, &fheight)) return;
    if (!monitor_containing(cx + cw / 2, cy + ch / 2, &tx, &ty, &twidth, &theight)) return;
    if (fx == tx && fy == ty) return;
    int dx = *x - fx, dy = *y - fy;
    // the new monitor can be smaller
    if (dx >= twidth) dx = 0;
    if (dy >= theight) dy = 0;
    *x = tx + dx;
    *y = ty + dy;
}

// Change the geometry of a fullscreen OS window to the one it had before being
// made fullscreen, leaving values for which nothing is known unchanged
void
get_geometry_before_fullscreen(OSWindow *w, int *x, int *y, int *width, int *height) {
    if (w->windowed_size.w > 0) {
        *width = w->windowed_size.w;
        *height = w->windowed_size.h;
    }
    if (global_state.is_wayland) return;
    if (w->windowed_position.is_set) {
        *x = w->windowed_position.x;
        *y = w->windowed_position.y;
    } else if (w->before_fullscreen.is_set) {
        *x = w->before_fullscreen.x;
        *y = w->before_fullscreen.y;
    } else return;
    move_to_monitor_of_fullscreen_window(w, x, y);
}

static PyObject *
get_os_window_geometry(PyObject *self UNUSED, PyObject *args) {
    // The geometry needed to re-create the OS Window, for fullscreen windows this is the geometry from before they were made fullscreen,
    // on the monitor they are currently on
    id_type wid;
    if (!PyArg_ParseTuple(args, "K", &wid)) return NULL;
    OSWindow *w = os_window_for_id(wid);
    if (!w || !w->handle || w->is_layer_shell) Py_RETURN_NONE;
    int x = 0, y = 0, width = 0, height = 0, state = WINDOW_NORMAL;
    glfwGetWindowSize(w->handle, &width, &height);
    if (!global_state.is_wayland) glfwGetWindowPos(w->handle, &x, &y);
    if (is_os_window_fullscreen(w)) {
        state = WINDOW_FULLSCREEN;
        get_geometry_before_fullscreen(w, &x, &y, &width, &height);
    } else if (glfwGetWindowAttrib(w->handle, GLFW_ICONIFIED)) state = WINDOW_MINIMIZED;
    else if (glfwGetWindowAttrib(w->handle, GLFW_MAXIMIZED)) state = WINDOW_MAXIMIZED;
    return Py_BuildValue("{si si si si si}", "x", x, "y", y, "width", width, "height", height, "state", state);
}

void
request_window_attention(id_type kitty_window_id, bool audio_bell) {
    OSWindow *w = os_window_for_kitty_window(kitty_window_id);
    if (w) {
        if (audio_bell) ring_audio_bell(w);
        // Requesting attention for a focused window is pointless and the
        // request would never be canceled as no bell indicator is shown
        if (OPT(window_alert_on_bell) && !w->is_focused) {
            w->bell_attention_requested = true;
            glfwRequestWindowAttention(w->handle);
        }
#ifdef __APPLE__
        if (OPT(macos_dock_badge_on_bell)) cocoa_set_dock_badge("!");
#endif
        glfwPostEmptyEvent();
    }
}

void
set_os_window_title(OSWindow *w, const char *title) {
    if (!title) {
        if (global_state.is_wayland) glfwWaylandRedrawCSDWindowTitle(w->handle);
        return;
    }
    static char buf[2048];
    strip_csi_(title, buf, arraysz(buf));
    glfwSetWindowTitle(w->handle, buf);
}

void
hide_mouse(OSWindow *w) {
    glfwSetInputMode(w->handle, GLFW_CURSOR, GLFW_CURSOR_HIDDEN);
    w->mouse_activate_deadline = -1;
}

bool
is_mouse_hidden(OSWindow *w) {
    return w->handle && glfwGetInputMode(w->handle, GLFW_CURSOR) == GLFW_CURSOR_HIDDEN;
}


void
swap_window_buffers(OSWindow *os_window) {
    if (glfwAreSwapsAllowed(os_window->handle)) {
        if (!gpu_surface_present(os_window->gpu_surface))
            log_error("Failed to present the GPU surface of OS Window: %llu with error: %s", os_window->id, gpu_last_error());
        glfwWindowContentsPresented(os_window->handle);
        os_window->keep_rendering_till_swap = 0;
        startup_timing_frame_presented();
    }
}

void
wakeup_main_loop(void) {
    glfwPostEmptyEvent();
}

bool
is_os_window_potentially_visible(OSWindow *w) {
    return (glfwGetWindowAttrib(w->handle, GLFW_ICONIFIED) || !glfwGetWindowAttrib(w->handle, GLFW_VISIBLE) || glfwGetWindowAttrib(w->handle, GLFW_OCCLUDED))
               ? false
               : true;
}

bool
should_os_window_be_rendered(OSWindow *w) {
    return is_os_window_potentially_visible(w) && glfwAreSwapsAllowed(w->handle);
}

static PyObject *
primary_monitor_size(PYNOARG) {
    GLFWmonitor *monitor = glfwGetPrimaryMonitor();
    const GLFWvidmode *mode = glfwGetVideoMode(monitor);
    if (mode == NULL) {
        PyErr_SetString(PyExc_ValueError, "Failed to get video mode for primary monitor");
        return NULL;
    }
    return Py_BuildValue("ii", mode->width, mode->height);
}

static PyObject *
get_monitor_workarea(PYNOARG) {
    int count = 0;
    GLFWmonitor **monitors = glfwGetMonitors(&count);
    if (count <= 0 || !monitors) return PyTuple_New(0);
    RAII_PyObject(result, PyTuple_New(count));
    if (!result) return NULL;
    for (int i = 0; i < count; i++) {
        int xpos = 0, ypos = 0, width = 0, height = 0;
        glfwGetMonitorWorkarea(monitors[i], &xpos, &ypos, &width, &height);
        PyObject *workarea = Py_BuildValue("iiii", xpos, ypos, width, height);
        if (!workarea) return NULL;
        PyTuple_SET_ITEM(result, i, workarea);
    }
    return Py_NewRef(result);
}

static PyObject *
get_monitor_geometry(PYNOARG) {
    // The full area of every monitor, unlike the work area this does not change
    // when the dock or panels are hidden, for example, by a fullscreen window
    int count = 0;
    GLFWmonitor **monitors = glfwGetMonitors(&count);
    if (count <= 0 || !monitors) return PyTuple_New(0);
    RAII_PyObject(result, PyTuple_New(count));
    if (!result) return NULL;
    for (int i = 0; i < count; i++) {
        int xpos, ypos, width, height;
        monitor_geometry(monitors[i], &xpos, &ypos, &width, &height);
        PyObject *geometry = Py_BuildValue("iiii", xpos, ypos, width, height);
        if (!geometry) return NULL;
        PyTuple_SET_ITEM(result, i, geometry);
    }
    return Py_NewRef(result);
}

static PyObject *
get_monitor_names(PYNOARG) {
    int count = 0;
    GLFWmonitor **monitors = glfwGetMonitors(&count);
    if (count <= 0 || !monitors) return PyTuple_New(0);
    RAII_PyObject(result, PyTuple_New(count));
    if (!result) return NULL;
    for (int i = 0; i < count; i++) {
        const char *name = glfwGetMonitorName(monitors[i]);
        const char *description = glfwGetMonitorDescription(monitors[i]);
        PyObject *x = Py_BuildValue("ss", name, description);
        if (!x) return NULL;
        PyTuple_SET_ITEM(result, i, x);
    }
    return Py_NewRef(result);
}


static PyObject *
primary_monitor_content_scale(PYNOARG) {
    GLFWmonitor *monitor = glfwGetPrimaryMonitor();
    float xscale = 1.0, yscale = 1.0;
    if (monitor) glfwGetMonitorContentScale(monitor, &xscale, &yscale);
    return Py_BuildValue("ff", xscale, yscale);
}

static PyObject *
x11_display(PYNOARG) {
    if (glfwGetX11Display) {
        return PyLong_FromVoidPtr(glfwGetX11Display());
    } else log_error("Failed to load glfwGetX11Display");
    Py_RETURN_NONE;
}

static PyObject *
wayland_compositor_data(PYNOARG) {
    pid_t pid = -1;
    const char *missing_capabilities = NULL;
    if (global_state.is_wayland && glfwWaylandCompositorPID) {
        pid = glfwWaylandCompositorPID();
        missing_capabilities = glfwWaylandMissingCapabilities();
    }
    return Py_BuildValue("Ls", (long long)pid, missing_capabilities);
}

static PyObject *
x11_window_id(PyObject UNUSED *self, PyObject *os_wid) {
    OSWindow *w = os_window_for_id(PyLong_AsUnsignedLongLong(os_wid));
    if (!w) {
        PyErr_SetString(PyExc_ValueError, "No OSWindow with the specified id found");
        return NULL;
    }
    if (!glfwGetX11Window) {
        PyErr_SetString(PyExc_RuntimeError, "Failed to load glfwGetX11Window");
        return NULL;
    }
    return PyLong_FromUnsignedLong(glfwGetX11Window(w->handle));
}

static PyObject *
cocoa_window_id(PyObject UNUSED *self, PyObject *os_wid) {
    OSWindow *w = os_window_for_id(PyLong_AsUnsignedLongLong(os_wid));
    if (!w) {
        PyErr_SetString(PyExc_ValueError, "No OSWindow with the specified id found");
        return NULL;
    }
    if (!glfwGetCocoaWindow) {
        PyErr_SetString(PyExc_RuntimeError, "Failed to load glfwGetCocoaWindow");
        return NULL;
    }
#ifdef __APPLE__
    return Py_BuildValue("l", (long)cocoa_window_number(glfwGetCocoaWindow(w->handle)));
#else
    PyErr_SetString(PyExc_RuntimeError, "cocoa_window_id() is only supported on Mac");
    return NULL;
#endif
}

static GLFWCursorShape
pointer_name_to_glfw_name(const char *name) {
    /* start name to glfw (auto generated by gen-key-constants.py do not edit) */
    if (strcmp(name, "arrow") == 0) return GLFW_DEFAULT_CURSOR;
    if (strcmp(name, "beam") == 0) return GLFW_TEXT_CURSOR;
    if (strcmp(name, "text") == 0) return GLFW_TEXT_CURSOR;
    if (strcmp(name, "pointer") == 0) return GLFW_POINTER_CURSOR;
    if (strcmp(name, "hand") == 0) return GLFW_POINTER_CURSOR;
    if (strcmp(name, "help") == 0) return GLFW_HELP_CURSOR;
    if (strcmp(name, "wait") == 0) return GLFW_WAIT_CURSOR;
    if (strcmp(name, "progress") == 0) return GLFW_PROGRESS_CURSOR;
    if (strcmp(name, "crosshair") == 0) return GLFW_CROSSHAIR_CURSOR;
    if (strcmp(name, "cell") == 0) return GLFW_CELL_CURSOR;
    if (strcmp(name, "vertical-text") == 0) return GLFW_VERTICAL_TEXT_CURSOR;
    if (strcmp(name, "move") == 0) return GLFW_MOVE_CURSOR;
    if (strcmp(name, "e-resize") == 0) return GLFW_E_RESIZE_CURSOR;
    if (strcmp(name, "ne-resize") == 0) return GLFW_NE_RESIZE_CURSOR;
    if (strcmp(name, "nw-resize") == 0) return GLFW_NW_RESIZE_CURSOR;
    if (strcmp(name, "n-resize") == 0) return GLFW_N_RESIZE_CURSOR;
    if (strcmp(name, "se-resize") == 0) return GLFW_SE_RESIZE_CURSOR;
    if (strcmp(name, "sw-resize") == 0) return GLFW_SW_RESIZE_CURSOR;
    if (strcmp(name, "s-resize") == 0) return GLFW_S_RESIZE_CURSOR;
    if (strcmp(name, "w-resize") == 0) return GLFW_W_RESIZE_CURSOR;
    if (strcmp(name, "ew-resize") == 0) return GLFW_EW_RESIZE_CURSOR;
    if (strcmp(name, "ns-resize") == 0) return GLFW_NS_RESIZE_CURSOR;
    if (strcmp(name, "nesw-resize") == 0) return GLFW_NESW_RESIZE_CURSOR;
    if (strcmp(name, "nwse-resize") == 0) return GLFW_NWSE_RESIZE_CURSOR;
    if (strcmp(name, "zoom-in") == 0) return GLFW_ZOOM_IN_CURSOR;
    if (strcmp(name, "zoom-out") == 0) return GLFW_ZOOM_OUT_CURSOR;
    if (strcmp(name, "alias") == 0) return GLFW_ALIAS_CURSOR;
    if (strcmp(name, "copy") == 0) return GLFW_COPY_CURSOR;
    if (strcmp(name, "not-allowed") == 0) return GLFW_NOT_ALLOWED_CURSOR;
    if (strcmp(name, "no-drop") == 0) return GLFW_NO_DROP_CURSOR;
    if (strcmp(name, "grab") == 0) return GLFW_GRAB_CURSOR;
    if (strcmp(name, "grabbing") == 0) return GLFW_GRABBING_CURSOR;
    /* end name to glfw */
    return GLFW_INVALID_CURSOR;
}

static PyObject *
is_css_pointer_name_valid(PyObject *self UNUSED, PyObject *name) {
    if (!PyUnicode_Check(name)) {
        PyErr_SetString(PyExc_TypeError, "pointer name must be a string");
        return NULL;
    }
    const char *q = PyUnicode_AsUTF8(name);
    if (strcmp(q, "default") == 0) { Py_RETURN_TRUE; }
    if (pointer_name_to_glfw_name(q) == GLFW_INVALID_CURSOR) { Py_RETURN_FALSE; }
    Py_RETURN_TRUE;
}

static const char *
glfw_name_to_css_pointer_name(GLFWCursorShape q) {
    switch (q) {
        case GLFW_INVALID_CURSOR: return "";
        /* start glfw to css (auto generated by gen-key-constants.py do not edit) */
        case GLFW_DEFAULT_CURSOR: return "default";
        case GLFW_TEXT_CURSOR: return "text";
        case GLFW_POINTER_CURSOR: return "pointer";
        case GLFW_HELP_CURSOR: return "help";
        case GLFW_WAIT_CURSOR: return "wait";
        case GLFW_PROGRESS_CURSOR: return "progress";
        case GLFW_CROSSHAIR_CURSOR: return "crosshair";
        case GLFW_CELL_CURSOR: return "cell";
        case GLFW_VERTICAL_TEXT_CURSOR: return "vertical-text";
        case GLFW_MOVE_CURSOR: return "move";
        case GLFW_E_RESIZE_CURSOR: return "e-resize";
        case GLFW_NE_RESIZE_CURSOR: return "ne-resize";
        case GLFW_NW_RESIZE_CURSOR: return "nw-resize";
        case GLFW_N_RESIZE_CURSOR: return "n-resize";
        case GLFW_SE_RESIZE_CURSOR: return "se-resize";
        case GLFW_SW_RESIZE_CURSOR: return "sw-resize";
        case GLFW_S_RESIZE_CURSOR: return "s-resize";
        case GLFW_W_RESIZE_CURSOR: return "w-resize";
        case GLFW_EW_RESIZE_CURSOR: return "ew-resize";
        case GLFW_NS_RESIZE_CURSOR: return "ns-resize";
        case GLFW_NESW_RESIZE_CURSOR: return "nesw-resize";
        case GLFW_NWSE_RESIZE_CURSOR: return "nwse-resize";
        case GLFW_ZOOM_IN_CURSOR: return "zoom-in";
        case GLFW_ZOOM_OUT_CURSOR: return "zoom-out";
        case GLFW_ALIAS_CURSOR: return "alias";
        case GLFW_COPY_CURSOR: return "copy";
        case GLFW_NOT_ALLOWED_CURSOR: return "not-allowed";
        case GLFW_NO_DROP_CURSOR: return "no-drop";
        case GLFW_GRAB_CURSOR: return "grab";
        case GLFW_GRABBING_CURSOR:
            return "grabbing";
            /* end glfw to css */
    }
    return "";
}

static PyObject *
pointer_name_to_css_name(PyObject *self UNUSED, PyObject *name) {
    if (!PyUnicode_Check(name)) {
        PyErr_SetString(PyExc_TypeError, "pointer name must be a string");
        return NULL;
    }
    GLFWCursorShape s = pointer_name_to_glfw_name(PyUnicode_AsUTF8(name));
    return PyUnicode_FromString(glfw_name_to_css_pointer_name(s));
}

static PyObject *
set_custom_cursor(PyObject *self UNUSED, PyObject *args) {
    int x = 0, y = 0;
    Py_ssize_t sz;
    PyObject *images;
    const char *shape;
    if (!PyArg_ParseTuple(args, "sO!|ii", &shape, &PyTuple_Type, &images, &x, &y)) return NULL;
    static GLFWimage gimages[16] = {{0}};
    size_t count = MIN((size_t)PyTuple_GET_SIZE(images), arraysz(gimages));
    for (size_t i = 0; i < count; i++) {
        if (!PyArg_ParseTuple(PyTuple_GET_ITEM(images, i), "s#ii", &gimages[i].pixels, &sz, &gimages[i].width, &gimages[i].height)) return NULL;
        if ((Py_ssize_t)gimages[i].width * gimages[i].height * 4 != sz) {
            PyErr_SetString(PyExc_ValueError, "The image data size does not match its width and height");
            return NULL;
        }
    }
    GLFWCursorShape gshape = pointer_name_to_glfw_name(shape);
    if (gshape == GLFW_INVALID_CURSOR) {
        PyErr_Format(PyExc_KeyError, "Unknown pointer shape: %s", shape);
        return NULL;
    }
    GLFWcursor *c = glfwCreateCursor(gimages, x, y, count);
    if (c == NULL) {
        PyErr_SetString(PyExc_ValueError, "Failed to create custom cursor from specified images");
        return NULL;
    }
    if (cursors[gshape].initialized && cursors[gshape].is_custom && cursors[gshape].glfw) { glfwDestroyCursor(cursors[gshape].glfw); }
    cursors[gshape].initialized = true;
    cursors[gshape].is_custom = true;
    cursors[gshape].glfw = c;
    Py_RETURN_NONE;
}

static void
render_frame_received(OSWindow *w) {
    w->render_state = RENDER_FRAME_READY;
    w->last_render_frame_received_at = monotonic();
    w->render_frame_stall_reported = false;
    // Frames are often requested after every render, so only wake up the main
    // loop if something is waiting for this frame, otherwise animations would
    // be sampled at the monitor refresh rate.
    if (w->tick_on_render_frame) {
        w->tick_on_render_frame = false;
        request_tick_callback();
    }
}

#ifdef __APPLE__
void
get_cocoa_key_equivalent(uint32_t key, int mods, char *cocoa_key, size_t key_sz, int *cocoa_mods) {
    memset(cocoa_key, 0, key_sz);
    // Menu accelerators come from kitty.conf, i.e. they are named in post-remap
    // terms. Invert the remap so the menu bar displays and triggers on the
    // physical key that now produces that modifier. Leaving cocoa_key empty
    // makes the caller skip this accelerator, which is what we want whenever the
    // physical combination cannot be named: Cocoa has no flag for hyper or meta,
    // so emitting one would silently produce a key equivalent with NO modifiers
    // at all - e.g. a bare "q" that quits kitty.
    int physical_mods;
    if (!invert_modifier_remap(mods, &physical_mods)) return;
    if (physical_mods & ~(GLFW_MOD_SHIFT | GLFW_MOD_CONTROL | GLFW_MOD_ALT | GLFW_MOD_SUPER | GLFW_MOD_CAPS_LOCK)) return;
    uint32_t ans = glfwGetCocoaKeyEquivalent(key, physical_mods, cocoa_mods);
    if (ans) encode_utf8(ans, cocoa_key);
}

static void
cocoa_frame_request_callback(GLFWwindow *window) {
    for (size_t i = 0; i < global_state.num_os_windows; i++) {
        if (global_state.os_windows[i].handle == window) {
            render_frame_received(global_state.os_windows + i);
            break;
        }
    }
}

void
request_frame_render(OSWindow *w) {
    glfwCocoaRequestRenderFrame(w->handle, cocoa_frame_request_callback);
    // Track the oldest unanswered request, so that a display link that has
    // stopped delivering frames is detected even though frames are
    // re-requested after every render, see is_render_deferred_by_frame_pacing()
    if (w->render_state != RENDER_FRAME_REQUESTED) w->render_frame_requested_at = monotonic();
    w->render_state = RENDER_FRAME_REQUESTED;
}

static PyObject *
py_recreate_global_menu(PyObject *self UNUSED, PyObject *args UNUSED) {
    cocoa_recreate_global_menu();
    Py_RETURN_NONE;
}

static PyObject *
py_clear_global_shortcuts(PyObject *self UNUSED, PyObject *args UNUSED) {
    cocoa_clear_global_shortcuts();
    Py_RETURN_NONE;
}
#else

static void
frame_request_callback(id_type os_window_id) {
    for (size_t i = 0; i < global_state.num_os_windows; i++) {
        if (global_state.os_windows[i].id == os_window_id) {
            render_frame_received(global_state.os_windows + i);
            break;
        }
    }
}

void
request_frame_render(OSWindow *w) {
    if (global_state.is_wayland) {
        // Some Wayland compositors are too fragile to handle multiple
        // render frame requests, see https://github.com/kovidgoyal/kitty/issues/2329
        if (w->render_state != RENDER_FRAME_REQUESTED) {
            w->render_state = RENDER_FRAME_REQUESTED;
            w->render_frame_requested_at = monotonic();
            glfwRequestWaylandFrameEvent(w->handle, w->id, frame_request_callback);
        }
    } else {
        // On X11 a frame is the next vertical blank of the monitor the window
        // is on, as reported by the Present extension. A request supersedes
        // any previous pending request.
        w->render_state = RENDER_FRAME_REQUESTED;
        w->render_frame_requested_at = monotonic();
        if (!glfwX11RequestFrameEvent || !glfwX11RequestFrameEvent(w->handle, w->id, frame_request_callback)) {
            // Never block rendering on a frame that will not arrive
            w->render_state = RENDER_FRAME_READY;
        }
    }
}

monotonic_t
os_window_frame_period(OSWindow *w) {
    const monotonic_t ans = glfwX11GetFramePeriod && !global_state.is_wayland ? glfwX11GetFramePeriod(w->handle) : 0;
    // Assume 60Hz if unknown
    return ans > 0 ? ans : 16667 * MONOTONIC_T_1e3;
}

void
dbus_notification_created_callback(unsigned long long notification_id, uint32_t new_notification_id, void *data UNUSED) {
    unsigned long new_id = new_notification_id;
    send_dbus_notification_event_to_python("created", notification_id, new_id);
}

static PyObject *
dbus_send_notification(PyObject *self UNUSED, PyObject *args, PyObject *kw) {
    int timeout = -1, urgency = 1;
    unsigned int replaces = 0;
    GLFWDBUSNotificationData d = {0};
    static const char *kwlist[] = {
        "app_name", "app_icon", "title", "body", "actions", "timeout", "urgency", "replaces", "category", "muted", "desktop_entry", "image_path", NULL};
    PyObject *actions = NULL;
    if (!PyArg_ParseTupleAndKeywords(
            args,
            kw,
            "ssssO!|iiIspss",
            (char **)kwlist,
            &d.app_name,
            &d.icon,
            &d.summary,
            &d.body,
            &PyDict_Type,
            &actions,
            &timeout,
            &urgency,
            &replaces,
            &d.category,
            &d.muted,
            &d.desktop_entry,
            &d.image_path))
        return NULL;
    if (!glfwDBusUserNotify) {
        PyErr_SetString(PyExc_RuntimeError, "Failed to load glfwDBusUserNotify, did you call glfw_init?");
        return NULL;
    }
    d.timeout = timeout;
    d.urgency = urgency & 3;
    d.replaces = replaces;
    RAII_ALLOC(const char *, aclist, calloc(2 * PyDict_Size(actions), sizeof(d.actions[0])));
    if (!aclist) { return PyErr_NoMemory(); }
    PyObject *key, *value;
    Py_ssize_t pos = 0;
    d.num_actions = 0;
    while (PyDict_Next(actions, &pos, &key, &value)) {
        if (!PyUnicode_Check(key) || !PyUnicode_Check(value)) {
            PyErr_SetString(PyExc_TypeError, "actions must be strings");
            return NULL;
        }
        if (PyUnicode_GET_LENGTH(key) == 0) {
            PyErr_SetString(PyExc_TypeError, "action names must be non-empty strings");
            return NULL;
        }
        aclist[d.num_actions] = PyUnicode_AsUTF8(key);
        if (!aclist[d.num_actions++]) return NULL;
        aclist[d.num_actions] = PyUnicode_AsUTF8(value);
        if (!aclist[d.num_actions++]) return NULL;
    }
    d.actions = aclist;
    unsigned long long notification_id = glfwDBusUserNotify(&d, dbus_notification_created_callback, NULL);
    return PyLong_FromUnsignedLongLong(notification_id);
}

static PyObject *
dbus_close_notification(PyObject *self UNUSED, PyObject *args) {
    unsigned int id;
    if (!PyArg_ParseTuple(args, "I", &id)) return NULL;
    GLFWDBUSNotificationData d = {.timeout = -9999, .urgency = 255};
    if (!glfwDBusUserNotify) {
        PyErr_SetString(PyExc_RuntimeError, "Failed to load glfwDBusUserNotify, did you call glfw_init?");
        return NULL;
    }
    if (glfwDBusUserNotify(&d, NULL, &id)) Py_RETURN_TRUE;
    Py_RETURN_FALSE;
}


#endif

static PyObject *
get_click_interval(PyObject *self UNUSED, PyObject *args UNUSED) {
    return PyFloat_FromDouble(monotonic_t_to_s_double(OPT(click_interval)));
}

static PyObject *
glfw_get_keyboard_repeat_interval(PyObject *self UNUSED, PyObject *args UNUSED) {
#define DEFAULT_KEYBOARD_REPEAT_INTERVAL_MS 30ll
    monotonic_t interval = ms_to_monotonic_t(DEFAULT_KEYBOARD_REPEAT_INTERVAL_MS);
    glfwGetKeyboardRepeatDelay(NULL, &interval);
    return PyFloat_FromDouble(monotonic_t_to_s_double(interval));
#undef DEFAULT_KEYBOARD_REPEAT_INTERVAL_MS
}

id_type
add_main_loop_timer(monotonic_t interval, bool repeats, timer_callback_fun callback, void *callback_data, timer_callback_fun free_callback) {
    return glfwAddTimer(interval, repeats, callback, callback_data, free_callback);
}

void
update_main_loop_timer(id_type timer_id, monotonic_t interval, bool enabled) {
    glfwUpdateTimer(timer_id, interval, enabled);
}

void
remove_main_loop_timer(id_type timer_id) {
    glfwRemoveTimer(timer_id);
}

void
run_main_loop(tick_callback_fun cb, void *cb_data) {
    glfwRunMainLoop(cb, cb_data);
}

void
stop_main_loop(void) {
    glfwStopMainLoop();
}

static PyObject *
strip_csi(PyObject *self UNUSED, PyObject *src) {
    if (!PyUnicode_Check(src)) {
        PyErr_SetString(PyExc_TypeError, "Unicode string expected");
        return NULL;
    }
    Py_ssize_t sz;
    const char *title = PyUnicode_AsUTF8AndSize(src, &sz);
    if (!title) return NULL;
    RAII_ALLOC(char, buf, malloc(sz + 1));
    if (!buf) { return PyErr_NoMemory(); }
    strip_csi_(title, buf, sz + 1);
    return PyUnicode_FromString(buf);
}

void
set_ignore_os_keyboard_processing(bool enabled) {
    glfwSetIgnoreOSKeyboardProcessing(enabled);
}

// set_options() runs before glfw is loaded at startup, and again on every config
// reload, so push the table from both places and no-op until glfw exists.
void
push_modifier_remap_to_glfw(void) {
    if (glfw_is_loaded) glfwSetModifierRemap(OPT(modifier_remap));
}

static void
decref_pyobj(void *x) {
    Py_XDECREF(x);
}

static GLFWDataChunk
get_clipboard_data(const char *mime_type, void *iter, GLFWClipboardType ct) {
    GLFWDataChunk ans = {.iter = iter, .free = decref_pyobj};
    if (global_state.boss == NULL) return ans;
    if (iter == NULL) {
        PyObject *c = PyObject_GetAttrString(global_state.boss, ct == GLFW_PRIMARY_SELECTION ? "primary_selection" : "clipboard");
        if (c == NULL) { return ans; }
        PyObject *i = PyObject_CallFunction(c, "s", mime_type);
        Py_DECREF(c);
        if (!i) { return ans; }
        ans.iter = i;
        return ans;
    }
    if (mime_type == NULL) {
        Py_XDECREF(iter);
        return ans;
    }

    PyObject *ret = PyObject_CallFunctionObjArgs(iter, NULL);
    if (ret == NULL) return ans;
    ans.data = PyBytes_AS_STRING(ret);
    ans.sz = PyBytes_GET_SIZE(ret);
    ans.free_data = ret;
    return ans;
}

static PyObject *
set_clipboard_data_types(PyObject *self UNUSED, PyObject *args) {
    PyObject *mta;
    int ctype;
    if (!PyArg_ParseTuple(args, "iO!", &ctype, &PyTuple_Type, &mta)) return NULL;
    if (glfwSetClipboardDataTypes) {
        const char **mime_types = calloc(PyTuple_GET_SIZE(mta), sizeof(char *));
        if (!mime_types) return PyErr_NoMemory();
        for (Py_ssize_t i = 0; i < PyTuple_GET_SIZE(mta); i++) mime_types[i] = PyUnicode_AsUTF8(PyTuple_GET_ITEM(mta, i));
        glfwSetClipboardDataTypes(ctype, mime_types, PyTuple_GET_SIZE(mta), get_clipboard_data);
        free(mime_types);
    } else log_error("GLFW not initialized cannot set clipboard data");
    if (PyErr_Occurred()) return NULL;
    Py_RETURN_NONE;
}

static bool
write_clipboard_data(void *callback, const char *data, size_t sz) {
    Py_ssize_t z = sz;
    if (data == NULL) {
        PyErr_SetString(PyExc_RuntimeError, "is_self_offer");
        return false;
    }
    PyObject *ret = PyObject_CallFunction(callback, "y#", data, z);
    bool ok = false;
    if (ret != NULL) {
        ok = true;
        Py_DECREF(ret);
    }
    return ok;
}

static PyObject *
get_clipboard_mime(PyObject *self UNUSED, PyObject *args) {
    int ctype;
    const char *mime;
    PyObject *callback;
    if (!PyArg_ParseTuple(args, "izO", &ctype, &mime, &callback)) return NULL;
    glfwGetClipboard(ctype, mime, write_clipboard_data, callback);
    if (PyErr_Occurred()) return NULL;
    Py_RETURN_NONE;
}

static PyObject *
is_layer_shell_supported(PyObject *self UNUSED, PyObject *args UNUSED) {
    return Py_NewRef(glfwIsLayerShellSupported() ? Py_True : Py_False);
}

static PyObject *
toggle_os_window_visibility(PyObject *self UNUSED, PyObject *args, PyObject *kw) {
    unsigned long long wid;
    int set_visible = -1, move_to_active_screen = 0;
    static const char *kwlist[] = {"os_window_id", "visible", "move_to_active_screen", NULL};
    if (!PyArg_ParseTupleAndKeywords(args, kw, "K|pp", (char **)kwlist, &wid, &set_visible, &move_to_active_screen)) return NULL;
    OSWindow *w = os_window_for_id(wid);
    if (!w || !w->handle) Py_RETURN_FALSE;
    bool is_visible = glfwGetWindowAttrib(w->handle, GLFW_VISIBLE) != 0;
    if (set_visible == -1) set_visible = !is_visible;
    else if (set_visible == is_visible) Py_RETURN_FALSE;
    set_os_window_visibility(w, set_visible, move_to_active_screen);
    Py_RETURN_TRUE;
}

static PyObject *
layer_shell_config_for_os_window(PyObject *self UNUSED, PyObject *wid) {
    if (!PyLong_Check(wid)) {
        PyErr_SetString(PyExc_TypeError, "os_window_id must be a int");
        return NULL;
    }
    id_type id = PyLong_AsUnsignedLongLong(wid);
    OSWindow *w = os_window_for_id(id);
    if (!w || !w->handle) Py_RETURN_NONE;
    const GLFWLayerShellConfig *c = glfwGetLayerShellConfig(w->handle);
    if (!c) Py_RETURN_NONE;
    return layer_shell_config_to_python(c);
}

static PyObject *
set_layer_shell_config(PyObject *self UNUSED, PyObject *args) {
    unsigned long long wid;
    PyObject *pylsc;
    if (!PyArg_ParseTuple(args, "KO", &wid, &pylsc)) return NULL;
    OSWindow *window = os_window_for_id(wid);
    if (!window || !window->handle || !window->is_layer_shell) Py_RETURN_FALSE;
    GLFWLayerShellConfig lsc = {0};
    if (!layer_shell_config_from_python(pylsc, &lsc)) return NULL;
    return Py_NewRef(set_layer_shell_config_for(window, &lsc) ? Py_True : Py_False);
}

static PyObject *
grab_keyboard(PyObject *self UNUSED, PyObject *action) {
    return Py_NewRef(glfwGrabKeyboard(action == Py_None ? 2 : PyObject_IsTrue(action)) ? Py_True : Py_False);
}

static PyObject *
draw_single_line_of_text(PyObject *self UNUSED, PyObject *args, PyObject *kw) {
    unsigned long long os_window_id;
    const char *text;
    unsigned int fg, bg;
    int width, padding_y = 2, max_width = 0;
    static const char *kwlist[] = {"os_window_id", "text", "fg", "bg", "width", "padding_y", "max_width", NULL};
    if (!PyArg_ParseTupleAndKeywords(args, kw, "KsIIi|ip", (char **)kwlist, &os_window_id, &text, &fg, &bg, &width, &padding_y, &max_width)) return NULL;
    OSWindow *w = os_window_for_id(os_window_id);
    if (!w || !w->fonts_data) {
        PyErr_SetString(PyExc_KeyError, "OS Window with specified id does not exist or has no fonts data");
        return NULL;
    }
    double font_sz_pts = w->fonts_data->font_sz_in_pts;
    double ydpi = w->fonts_data->logical_dpi_y;
    size_t height = (size_t)w->fonts_data->fcm.cell_height + padding_y;
    size_t buf_sz = (size_t)width * height * 4;
    RAII_PyObject(ans, PyBytes_FromStringAndSize(NULL, buf_sz));
    if (!ans) return NULL;
    size_t actual_width = width;
    if (!draw_window_title(font_sz_pts, ydpi, text, fg, bg, (uint8_t *)PyBytes_AS_STRING(ans), width, height, max_width ? &actual_width : NULL)) {
        if (!PyErr_Occurred()) PyErr_SetString(PyExc_RuntimeError, "Failed to render text");
        return NULL;
    }
    if (actual_width < (size_t)width) {
        if (_PyBytes_Resize(&ans, actual_width * height * 4) < 0) return NULL;
    }
    return Py_BuildValue("Oi", ans, (int)actual_width);
}

static bool
get_thumbnail(PyObject *thumbnails, GLFWimage *thumbnail, int idx) {
    RAII_PyObject(t, PySequence_GetItem(thumbnails, idx));
    if (!PyTuple_Check(t) || PyTuple_GET_SIZE(t) != 3) {
        PyErr_SetString(PyExc_TypeError, "thumbnail must be a 3-tuple");
        return false;
    }
    thumbnail->pixels = (uint8_t *)PyBytes_AS_STRING(PyTuple_GET_ITEM(t, 0));
    thumbnail->width = PyLong_AsUnsignedLong(PyTuple_GET_ITEM(t, 1));
    thumbnail->height = PyLong_AsUnsignedLong(PyTuple_GET_ITEM(t, 2));
    return true;
}

bool
change_drag_image(int idx) {
    if (!global_state.drag_source.from_os_window) return false;
    OSWindow *w = os_window_for_id(global_state.drag_source.from_os_window);
    if (!w || !w->handle) {
        errno = EINVAL;
        return false;
    }
    if (global_state.drag_source.thumbnail_idx == idx) return true;
    GLFWimage thumbnail = {0};
    if (idx >= 0 && global_state.drag_source.thumbnails && idx < PySequence_Size(global_state.drag_source.thumbnails)) {
        if (!get_thumbnail(global_state.drag_source.thumbnails, &thumbnail, idx)) {
            errno = ENOMEM;
            PyErr_Clear();
            return NULL;
        }
        global_state.drag_source.thumbnail_idx = idx;
    } else global_state.drag_source.thumbnail_idx = -1;
    errno = glfwStartDrag(w->handle, NULL, 0, thumbnail.pixels ? &thumbnail : NULL, -2, false);
    return errno == 0;
}

static PyObject *
change_drag_thumbnail(PyObject *self UNUSED, PyObject *args) {
    unsigned long long os_window_id;
    int idx = -1;
    if (!PyArg_ParseTuple(args, "K|i", &os_window_id, &idx)) return NULL;
    if (global_state.drag_source.thumbnail_idx == idx) Py_RETURN_NONE;
    OSWindow *w = os_window_for_id(os_window_id);
    if (!w || !w->handle) {
        PyErr_SetString(PyExc_KeyError, "OS Window with specified id does not exist");
        return NULL;
    }
    GLFWimage thumbnail = {0};
    if (idx >= 0 && global_state.drag_source.thumbnails && idx < PySequence_Size(global_state.drag_source.thumbnails)) {
        if (!get_thumbnail(global_state.drag_source.thumbnails, &thumbnail, idx)) return NULL;
        global_state.drag_source.thumbnail_idx = idx;
    } else global_state.drag_source.thumbnail_idx = -1;
    global_state.drag_source.from_os_window = w->id;
    global_state.drag_source.from_window = 0;
    errno = glfwStartDrag(w->handle, NULL, 0, thumbnail.pixels ? &thumbnail : NULL, -2, false);
    if (errno != 0) {
        PyErr_SetFromErrno(PyExc_OSError);
        return NULL;
    }
    Py_RETURN_NONE;
}

int
start_window_drag(Window *w, bool in_test_mode) {
    OSWindow *osw = os_window_for_kitty_window(w->id);
    if (!osw || (!in_test_mode && !osw->handle)) return EINVAL;
    if (!in_test_mode && !(
                             // Deny the drag start if mouse is not still pressed and over the originating window
                             osw->mouse_button_pressed[GLFW_MOUSE_BUTTON_LEFT] && global_state.mouse_hover_in_window == w->id))
        return EPERM;
    RAII_ALLOC(GLFWDragSourceItem, items, calloc(w->drag_source.num_mimes, sizeof(GLFWDragSourceItem)));
    if (!items) return ENOMEM;
    for (size_t i = 0; i < w->drag_source.num_mimes; i++) {
        items[i].mime_type = w->drag_source.items[i].mime_type;
        items[i].is_remote_client = w->drag_source.is_remote_client;
        items[i].optional_data = (char *)w->drag_source.items[i].optional_data;
        items[i].data_size = w->drag_source.items[i].data_size;
#ifndef __APPLE__
        if (w->drag_source.is_remote_client && w->drag_source.items[i].is_uri_list) {
            // On platforms other than macOS we treat the request for data for
            // this MIME type as a trigger to start remote download. On macOS
            // requests for individual items from this list will come in.
            items[i].optional_data = NULL;
            items[i].data_size = 0;
        }
#endif
    }
    size_t num_images = 0;
    for (size_t i = 0; i < arraysz(w->drag_source.images); i++)
        if (w->drag_source.images[i].data) num_images++;
    RAII_PyObject(images, PyTuple_New(num_images));
    if (!images) {
        PyErr_Clear();
        return ENOMEM;
    }
    for (size_t i = 0, n = 0; i < arraysz(w->drag_source.images); i++) {
        if (w->drag_source.images[i].data) {
            PyObject *t = Py_BuildValue(
                "y#ii", w->drag_source.images[i].data, w->drag_source.images[i].sz, w->drag_source.images[i].width, w->drag_source.images[i].height);
            if (!t) {
                PyErr_Clear();
                return ENOMEM;
            }
            PyTuple_SET_ITEM(images, n, t);
            n++;
        }
    }
    GLFWimage thumbnail = {0};
    if (w->drag_source.img_idx < num_images && !get_thumbnail(images, &thumbnail, w->drag_source.img_idx)) return ENOMEM;
    free_drag_source();
    global_state.drag_source.thumbnails = Py_NewRef(images);
    global_state.drag_source.is_active = true;
    global_state.drag_source.needs_toplevel_on_wayland = true;
    global_state.drag_source.from_window = w->id;
    global_state.drag_source.from_os_window = osw->id;
    global_state.drag_source.thumbnail_idx = w->drag_source.img_idx < num_images ? (int)w->drag_source.img_idx : -1;
    global_state.tracked_drag_in_window = 0; // this is now an OS global drag
    // which consumes the release of the button
    cancel_mouse_grab();
    if (in_test_mode) return 0;
    GLFWDragOperationType ops = GLFW_DRAG_OPERATION_NONE;
    if (w->drag_source.allowed_operations & 1) ops |= GLFW_DRAG_OPERATION_COPY;
    if (w->drag_source.allowed_operations & 2) ops |= GLFW_DRAG_OPERATION_MOVE;
    int ret = glfwStartDrag(osw->handle, items, w->drag_source.num_mimes, thumbnail.pixels ? &thumbnail : NULL, ops, true);
    if (ret != 0) free_drag_source();
    return ret;
}


static PyObject *
start_drag_with_data(PyObject *self UNUSED, PyObject *args, PyObject *kw) {
    static const char *kwlist[] = {"os_window_id", "data_map", "thumbnails", "operations", NULL};
    unsigned long long os_window_id;
    PyObject *data_map;
    int operations = GLFW_DRAG_OPERATION_MOVE;
    PyObject *thumbnails = NULL;
    if (!PyArg_ParseTupleAndKeywords(args, kw, "KO!|Oi", (char **)kwlist, &os_window_id, &PyDict_Type, &data_map, &thumbnails, &operations)) return NULL;
    OSWindow *w = os_window_for_id(os_window_id);
    if (!w || !w->handle) {
        PyErr_SetString(PyExc_KeyError, "OS Window with specified id does not exist");
        return NULL;
    }
    GLFWimage thumbnail = {0};
    if (!PySequence_Check(thumbnails)) {
        PyErr_SetString(PyExc_TypeError, "thumbnails must be a sequence");
        return NULL;
    }
    if (thumbnails && PySequence_Size(thumbnails) && !get_thumbnail(thumbnails, &thumbnail, 0)) return NULL;
    RAII_ALLOC(GLFWDragSourceItem, items, calloc(PyDict_Size(data_map), sizeof(GLFWDragSourceItem)));
    if (!items) {
        PyErr_NoMemory();
        return NULL;
    }
    PyObject *key, *value;
    Py_ssize_t pos = 0;
    size_t num = 0;
    bool needs_toplevel_on_wayland = false;
    while (PyDict_Next(data_map, &pos, &key, &value)) {
        if (!PyUnicode_Check(key)) {
            PyErr_SetString(PyExc_TypeError, "data_map must have string keys");
            return NULL;
        }
        if (!PyBytes_Check(value)) {
            PyErr_SetString(PyExc_TypeError, "data_map must have bytes values");
            return NULL;
        }
        GLFWDragSourceItem *item = items + num++;
        item->mime_type = PyUnicode_AsUTF8(key);
        item->optional_data = PyBytes_AS_STRING(value);
        item->data_size = PyBytes_GET_SIZE(value);
        if (global_state.is_wayland) {
            int mime_num = is_droppable_mime(item->mime_type);
            if (mime_num == TAB_DRAG_MIME_NUMBER || mime_num == WINDOW_DRAG_MIME_NUMBER) needs_toplevel_on_wayland = true;
        }
    }
    free_drag_source();
    global_state.drag_source.is_active = true;
    global_state.drag_source.needs_toplevel_on_wayland = needs_toplevel_on_wayland;
    global_state.drag_source.drag_data = Py_NewRef(data_map);
    if (thumbnails) global_state.drag_source.thumbnails = Py_NewRef(thumbnails);
    global_state.drag_source.thumbnail_idx = thumbnail.pixels ? 0 : -1;
    errno = glfwStartDrag(w->handle, items, num, thumbnail.pixels ? &thumbnail : NULL, operations, needs_toplevel_on_wayland);
    if (errno != 0) {
        PyErr_SetFromErrno(PyExc_OSError);
        free_drag_source();
        return NULL;
    }
    Py_RETURN_NONE;
}

// Boilerplate {{{

static PyMethodDef module_methods[] = {
    METHODB(set_custom_cursor, METH_VARARGS),
    METHODB(is_css_pointer_name_valid, METH_O),
    {"toggle_os_window_visibility", (PyCFunction)(void (*)(void))(toggle_os_window_visibility), METH_VARARGS | METH_KEYWORDS, NULL},
    METHODB(layer_shell_config_for_os_window, METH_O),
    METHODB(set_layer_shell_config, METH_VARARGS),
    METHODB(grab_keyboard, METH_O),
    METHODB(pointer_name_to_css_name, METH_O),
    {"create_os_window", (PyCFunction)(void (*)(void))(create_os_window), METH_VARARGS | METH_KEYWORDS, NULL},
    {"start_drag_with_data", (PyCFunction)(void (*)(void))(start_drag_with_data), METH_VARARGS | METH_KEYWORDS, NULL},
    METHODB(change_drag_thumbnail, METH_VARARGS),
    {"draw_single_line_of_text", (PyCFunction)(void (*)(void))(draw_single_line_of_text), METH_VARARGS | METH_KEYWORDS, NULL},
    METHODB(set_default_window_icon, METH_VARARGS),
    METHODB(set_os_window_icon, METH_VARARGS),
    METHODB(set_clipboard_data_types, METH_VARARGS),
    METHODB(get_clipboard_mime, METH_VARARGS),
    METHODB(toggle_secure_input, METH_NOARGS),
    METHODB(macos_cycle_through_os_windows, METH_O),
    METHODB(get_content_scale_for_window, METH_NOARGS),
    METHODB(ring_bell, METH_VARARGS),
    METHODB(request_attention, METH_VARARGS),
    METHODB(cancel_bell_attention, METH_O),
    METHODB(toggle_fullscreen, METH_VARARGS),
    METHODB(toggle_maximized, METH_VARARGS),
    METHODB(change_os_window_state, METH_VARARGS),
    METHODB(get_os_window_geometry, METH_VARARGS),
    METHODB(glfw_window_hint, METH_VARARGS),
    METHODB(x11_display, METH_NOARGS),
    METHODB(wayland_compositor_data, METH_NOARGS),
    METHODB(get_click_interval, METH_NOARGS),
    METHODB(glfw_get_keyboard_repeat_interval, METH_NOARGS),
    METHODB(glfw_get_icon_theme_name, METH_NOARGS),
    METHODB(is_layer_shell_supported, METH_NOARGS),
    METHODB(x11_window_id, METH_O),
    METHODB(strip_csi, METH_O),
#ifndef __APPLE__
    METHODB(dbus_close_notification, METH_VARARGS),
    METHODB(dbus_set_notification_callback, METH_O),
    METHODB(dbus_monitor_session_state, METH_O),
    {"dbus_send_notification", (PyCFunction)(void (*)(void))(dbus_send_notification), METH_KEYWORDS | METH_VARARGS, NULL},
#else
    {"cocoa_recreate_global_menu", (PyCFunction)py_recreate_global_menu, METH_NOARGS, ""},
    {"cocoa_clear_global_shortcuts", (PyCFunction)py_clear_global_shortcuts, METH_NOARGS, ""},
#endif
    METHODB(cocoa_window_id, METH_O),
    METHODB(cocoa_hide_app, METH_NOARGS),
    METHODB(cocoa_hide_other_apps, METH_NOARGS),
    METHODB(cocoa_minimize_os_window, METH_VARARGS),
    {"glfw_wayland_inject_init", (PyCFunction)glfw_wayland_inject_init, METH_VARARGS, ""},
    {"glfw_wayland_inject_terminate", (PyCFunction)glfw_wayland_inject_terminate, METH_NOARGS, ""},
    {"glfw_wayland_inject_mouse_motion_absolute", (PyCFunction)glfw_wayland_inject_mouse_motion_absolute, METH_VARARGS, ""},
    {"glfw_wayland_inject_mouse_button", (PyCFunction)glfw_wayland_inject_mouse_button, METH_VARARGS, ""},
    {"glfw_wayland_inject_key", (PyCFunction)glfw_wayland_inject_key, METH_VARARGS, ""},
    {"glfw_init", (PyCFunction)glfw_init, METH_VARARGS, ""},
    {"glfw_terminate", (PyCFunction)glfw_terminate, METH_NOARGS, ""},
    {"glfw_get_physical_dpi", (PyCFunction)glfw_get_physical_dpi, METH_NOARGS, ""},
    {"glfw_get_key_name", (PyCFunction)glfw_get_key_name, METH_VARARGS, ""},
    {"glfw_get_system_color_theme", (PyCFunction)glfw_get_system_color_theme, METH_VARARGS, ""},
    {"glfw_primary_monitor_size", (PyCFunction)primary_monitor_size, METH_NOARGS, ""},
    {"glfw_get_monitor_geometry", (PyCFunction)get_monitor_geometry, METH_NOARGS, ""},
    {"glfw_get_monitor_workarea", (PyCFunction)get_monitor_workarea, METH_NOARGS, ""},
    {"glfw_get_monitor_names", (PyCFunction)get_monitor_names, METH_NOARGS, ""},
    {"glfw_primary_monitor_content_scale", (PyCFunction)primary_monitor_content_scale, METH_NOARGS, ""},
    {NULL, NULL, 0, NULL} /* Sentinel */
};

void
cleanup_glfw(void) {
    if (logo.pixels) free((void *)logo.pixels);
    logo.pixels = NULL;
    Py_CLEAR(edge_spacing_func);
#ifndef __APPLE__
    Py_CLEAR(dbus_notification_callback);
    Py_CLEAR(dbus_session_state_callback);
    release_freetype_render_context(bold_render_ctx);
    release_freetype_render_context(normal_render_ctx);
    release_freetype_render_context(csd_title_render_ctx);
#endif
}

bool
init_glfw(PyObject *m) {
    if (PyModule_AddFunctions(m, module_methods) != 0) return false;
    register_at_exit_cleanup_func(GLFW_CLEANUP_FUNC, cleanup_glfw);

// constants {{{
#define ADDC(n) \
    if (PyModule_AddIntConstant(m, #n, n) != 0) return false;
    ADDC(GLFW_DRAG_OPERATION_NONE);
    ADDC(GLFW_DRAG_OPERATION_MOVE);
    ADDC(GLFW_DRAG_OPERATION_COPY);
    ADDC(GLFW_DRAG_OPERATION_GENERIC);
    ADDC(GLFW_RELEASE);
    ADDC(GLFW_PRESS);
    ADDC(GLFW_REPEAT);
    ADDC(true);
    ADDC(false);
    ADDC(GLFW_PRIMARY_SELECTION);
    ADDC(GLFW_CLIPBOARD);
    ADDC(GLFW_LAYER_SHELL_NONE);
    ADDC(GLFW_LAYER_SHELL_PANEL);
    ADDC(GLFW_LAYER_SHELL_BACKGROUND);
    ADDC(GLFW_LAYER_SHELL_TOP);
    ADDC(GLFW_LAYER_SHELL_OVERLAY);
    ADDC(GLFW_FOCUS_NOT_ALLOWED);
    ADDC(GLFW_FOCUS_EXCLUSIVE);
    ADDC(GLFW_FOCUS_ON_DEMAND);
    ADDC(GLFW_EDGE_TOP);
    ADDC(GLFW_EDGE_BOTTOM);
    ADDC(GLFW_EDGE_LEFT);
    ADDC(GLFW_EDGE_RIGHT);
    ADDC(GLFW_EDGE_CENTER);
    ADDC(GLFW_EDGE_NONE);
    ADDC(GLFW_EDGE_CENTER_SIZED);
    ADDC(GLFW_COLOR_SCHEME_NO_PREFERENCE);
    ADDC(GLFW_COLOR_SCHEME_DARK);
    ADDC(GLFW_COLOR_SCHEME_LIGHT);

    /* start glfw functional keys (auto generated by gen-key-constants.py do not edit) */
    ADDC(GLFW_FKEY_ESCAPE);
    ADDC(GLFW_FKEY_ENTER);
    ADDC(GLFW_FKEY_TAB);
    ADDC(GLFW_FKEY_BACKSPACE);
    ADDC(GLFW_FKEY_INSERT);
    ADDC(GLFW_FKEY_DELETE);
    ADDC(GLFW_FKEY_LEFT);
    ADDC(GLFW_FKEY_RIGHT);
    ADDC(GLFW_FKEY_UP);
    ADDC(GLFW_FKEY_DOWN);
    ADDC(GLFW_FKEY_PAGE_UP);
    ADDC(GLFW_FKEY_PAGE_DOWN);
    ADDC(GLFW_FKEY_HOME);
    ADDC(GLFW_FKEY_END);
    ADDC(GLFW_FKEY_CAPS_LOCK);
    ADDC(GLFW_FKEY_SCROLL_LOCK);
    ADDC(GLFW_FKEY_NUM_LOCK);
    ADDC(GLFW_FKEY_PRINT_SCREEN);
    ADDC(GLFW_FKEY_PAUSE);
    ADDC(GLFW_FKEY_MENU);
    ADDC(GLFW_FKEY_F1);
    ADDC(GLFW_FKEY_F2);
    ADDC(GLFW_FKEY_F3);
    ADDC(GLFW_FKEY_F4);
    ADDC(GLFW_FKEY_F5);
    ADDC(GLFW_FKEY_F6);
    ADDC(GLFW_FKEY_F7);
    ADDC(GLFW_FKEY_F8);
    ADDC(GLFW_FKEY_F9);
    ADDC(GLFW_FKEY_F10);
    ADDC(GLFW_FKEY_F11);
    ADDC(GLFW_FKEY_F12);
    ADDC(GLFW_FKEY_F13);
    ADDC(GLFW_FKEY_F14);
    ADDC(GLFW_FKEY_F15);
    ADDC(GLFW_FKEY_F16);
    ADDC(GLFW_FKEY_F17);
    ADDC(GLFW_FKEY_F18);
    ADDC(GLFW_FKEY_F19);
    ADDC(GLFW_FKEY_F20);
    ADDC(GLFW_FKEY_F21);
    ADDC(GLFW_FKEY_F22);
    ADDC(GLFW_FKEY_F23);
    ADDC(GLFW_FKEY_F24);
    ADDC(GLFW_FKEY_F25);
    ADDC(GLFW_FKEY_F26);
    ADDC(GLFW_FKEY_F27);
    ADDC(GLFW_FKEY_F28);
    ADDC(GLFW_FKEY_F29);
    ADDC(GLFW_FKEY_F30);
    ADDC(GLFW_FKEY_F31);
    ADDC(GLFW_FKEY_F32);
    ADDC(GLFW_FKEY_F33);
    ADDC(GLFW_FKEY_F34);
    ADDC(GLFW_FKEY_F35);
    ADDC(GLFW_FKEY_KP_0);
    ADDC(GLFW_FKEY_KP_1);
    ADDC(GLFW_FKEY_KP_2);
    ADDC(GLFW_FKEY_KP_3);
    ADDC(GLFW_FKEY_KP_4);
    ADDC(GLFW_FKEY_KP_5);
    ADDC(GLFW_FKEY_KP_6);
    ADDC(GLFW_FKEY_KP_7);
    ADDC(GLFW_FKEY_KP_8);
    ADDC(GLFW_FKEY_KP_9);
    ADDC(GLFW_FKEY_KP_DECIMAL);
    ADDC(GLFW_FKEY_KP_DIVIDE);
    ADDC(GLFW_FKEY_KP_MULTIPLY);
    ADDC(GLFW_FKEY_KP_SUBTRACT);
    ADDC(GLFW_FKEY_KP_ADD);
    ADDC(GLFW_FKEY_KP_ENTER);
    ADDC(GLFW_FKEY_KP_EQUAL);
    ADDC(GLFW_FKEY_KP_SEPARATOR);
    ADDC(GLFW_FKEY_KP_LEFT);
    ADDC(GLFW_FKEY_KP_RIGHT);
    ADDC(GLFW_FKEY_KP_UP);
    ADDC(GLFW_FKEY_KP_DOWN);
    ADDC(GLFW_FKEY_KP_PAGE_UP);
    ADDC(GLFW_FKEY_KP_PAGE_DOWN);
    ADDC(GLFW_FKEY_KP_HOME);
    ADDC(GLFW_FKEY_KP_END);
    ADDC(GLFW_FKEY_KP_INSERT);
    ADDC(GLFW_FKEY_KP_DELETE);
    ADDC(GLFW_FKEY_KP_BEGIN);
    ADDC(GLFW_FKEY_MEDIA_PLAY);
    ADDC(GLFW_FKEY_MEDIA_PAUSE);
    ADDC(GLFW_FKEY_MEDIA_PLAY_PAUSE);
    ADDC(GLFW_FKEY_MEDIA_REVERSE);
    ADDC(GLFW_FKEY_MEDIA_STOP);
    ADDC(GLFW_FKEY_MEDIA_FAST_FORWARD);
    ADDC(GLFW_FKEY_MEDIA_REWIND);
    ADDC(GLFW_FKEY_MEDIA_TRACK_NEXT);
    ADDC(GLFW_FKEY_MEDIA_TRACK_PREVIOUS);
    ADDC(GLFW_FKEY_MEDIA_RECORD);
    ADDC(GLFW_FKEY_LOWER_VOLUME);
    ADDC(GLFW_FKEY_RAISE_VOLUME);
    ADDC(GLFW_FKEY_MUTE_VOLUME);
    ADDC(GLFW_FKEY_LEFT_SHIFT);
    ADDC(GLFW_FKEY_LEFT_CONTROL);
    ADDC(GLFW_FKEY_LEFT_ALT);
    ADDC(GLFW_FKEY_LEFT_SUPER);
    ADDC(GLFW_FKEY_LEFT_HYPER);
    ADDC(GLFW_FKEY_LEFT_META);
    ADDC(GLFW_FKEY_RIGHT_SHIFT);
    ADDC(GLFW_FKEY_RIGHT_CONTROL);
    ADDC(GLFW_FKEY_RIGHT_ALT);
    ADDC(GLFW_FKEY_RIGHT_SUPER);
    ADDC(GLFW_FKEY_RIGHT_HYPER);
    ADDC(GLFW_FKEY_RIGHT_META);
    ADDC(GLFW_FKEY_ISO_LEVEL3_SHIFT);
    ADDC(GLFW_FKEY_ISO_LEVEL5_SHIFT);
    /* end glfw functional keys */
    // --- Modifiers ---------------------------------------------------------------
    ADDC(GLFW_MOD_SHIFT);
    ADDC(GLFW_MOD_CONTROL);
    ADDC(GLFW_MOD_ALT);
    ADDC(GLFW_MOD_SUPER);
    ADDC(GLFW_MOD_HYPER);
    ADDC(GLFW_MOD_META);
    ADDC(GLFW_MOD_KITTY);
    ADDC(GLFW_MOD_CAPS_LOCK);
    ADDC(GLFW_MOD_NUM_LOCK);

    // --- Mouse -------------------------------------------------------------------
    ADDC(GLFW_MOUSE_BUTTON_1);
    ADDC(GLFW_MOUSE_BUTTON_2);
    ADDC(GLFW_MOUSE_BUTTON_3);
    ADDC(GLFW_MOUSE_BUTTON_4);
    ADDC(GLFW_MOUSE_BUTTON_5);
    ADDC(GLFW_MOUSE_BUTTON_6);
    ADDC(GLFW_MOUSE_BUTTON_7);
    ADDC(GLFW_MOUSE_BUTTON_8);
    ADDC(GLFW_MOUSE_BUTTON_LAST);
    ADDC(GLFW_MOUSE_BUTTON_LEFT);
    ADDC(GLFW_MOUSE_BUTTON_RIGHT);
    ADDC(GLFW_MOUSE_BUTTON_MIDDLE);


    // --- Joystick ----------------------------------------------------------------
    ADDC(GLFW_JOYSTICK_1);
    ADDC(GLFW_JOYSTICK_2);
    ADDC(GLFW_JOYSTICK_3);
    ADDC(GLFW_JOYSTICK_4);
    ADDC(GLFW_JOYSTICK_5);
    ADDC(GLFW_JOYSTICK_6);
    ADDC(GLFW_JOYSTICK_7);
    ADDC(GLFW_JOYSTICK_8);
    ADDC(GLFW_JOYSTICK_9);
    ADDC(GLFW_JOYSTICK_10);
    ADDC(GLFW_JOYSTICK_11);
    ADDC(GLFW_JOYSTICK_12);
    ADDC(GLFW_JOYSTICK_13);
    ADDC(GLFW_JOYSTICK_14);
    ADDC(GLFW_JOYSTICK_15);
    ADDC(GLFW_JOYSTICK_16);
    ADDC(GLFW_JOYSTICK_LAST);


    // --- Error codes -------------------------------------------------------------
    ADDC(GLFW_NOT_INITIALIZED);
    ADDC(GLFW_INVALID_ENUM);
    ADDC(GLFW_INVALID_VALUE);
    ADDC(GLFW_OUT_OF_MEMORY);
    ADDC(GLFW_API_UNAVAILABLE);
    ADDC(GLFW_VERSION_UNAVAILABLE);
    ADDC(GLFW_PLATFORM_ERROR);
    ADDC(GLFW_FORMAT_UNAVAILABLE);

    // ---
    ADDC(GLFW_FOCUSED);
    ADDC(GLFW_ICONIFIED);
    ADDC(GLFW_RESIZABLE);
    ADDC(GLFW_VISIBLE);
    ADDC(GLFW_DECORATED);
    ADDC(GLFW_AUTO_ICONIFY);
    ADDC(GLFW_FLOATING);

    // ---
    ADDC(GLFW_REFRESH_RATE);

    // ---
    ADDC(GLFW_CURSOR);
    ADDC(GLFW_STICKY_KEYS);
    ADDC(GLFW_STICKY_MOUSE_BUTTONS);

    // ---
    ADDC(GLFW_CURSOR_NORMAL);
    ADDC(GLFW_CURSOR_HIDDEN);
    ADDC(GLFW_CURSOR_DISABLED);

    // ---
    ADDC(GLFW_CONNECTED);
    ADDC(GLFW_DISCONNECTED);
#undef ADDC
    // }}}

    return true;
}
