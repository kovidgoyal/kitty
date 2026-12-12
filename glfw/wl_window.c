//========================================================================
// GLFW 3.4 Wayland - www.glfw.org
//------------------------------------------------------------------------
// Copyright (c) 2014 Jonas Ådahl <jadahl@gmail.com>
//
// This software is provided 'as-is', without any express or implied
// warranty. In no event will the authors be held liable for any damages
// arising from the use of this software.
//
// Permission is granted to anyone to use this software for any purpose,
// including commercial applications, and to alter it and redistribute it
// freely, subject to the following restrictions:
//
// 1. The origin of this software must not be misrepresented; you must not
//    claim that you wrote the original software. If you use this software
//    in a product, an acknowledgment in the product documentation would
//    be appreciated but is not required.
//
// 2. Altered source versions must be plainly marked as such, and must not
//    be misrepresented as being the original software.
//
// 3. This notice may not be removed or altered from any source
//    distribution.
//
//========================================================================
// It is fine to use C99 in this file because it will not be built with VS
//========================================================================

#define _GNU_SOURCE

#include "internal.h"
#include "backend_utils.h"
#include "linux_notify.h"
#include "linux_session_monitor.h"
#include "linux_desktop_settings.h"
#include "wl_client_side_decorations.h"
#include "../kitty/monotonic.h"

#include <stdio.h>
#include <stdlib.h>
#include <errno.h>
#include <string.h>
#include <fcntl.h>
#include <poll.h>
#include <sys/mman.h>
#include <assert.h>
#include <unistd.h>

#define debug debug_rendering

static bool
is_layer_shell(_GLFWwindow *window) {
    return window->wl.layer_shell.config.type != GLFW_LAYER_SHELL_NONE;
}

static void
inhibit_shortcuts_for(_GLFWwindow *window, bool inhibit) {
    if (inhibit) {
        if (window->wl.keyboard_shortcuts_inhibitor) return;
        window->wl.keyboard_shortcuts_inhibitor =
            zwp_keyboard_shortcuts_inhibit_manager_v1_inhibit_shortcuts(_glfw.wl.keyboard_shortcuts_inhibit_manager, window->wl.surface, _glfw.wl.seat);
    } else {
        if (!window->wl.keyboard_shortcuts_inhibitor) return;
        zwp_keyboard_shortcuts_inhibitor_v1_destroy(window->wl.keyboard_shortcuts_inhibitor);
        window->wl.keyboard_shortcuts_inhibitor = NULL;
    }
}

static void
activation_token_done(void *data, struct xdg_activation_token_v1 *xdg_token, const char *token) {
    for (size_t i = 0; i < _glfw.wl.activation_requests.sz; i++) {
        glfw_wl_xdg_activation_request *r = _glfw.wl.activation_requests.array + i;
        if (r->request_id == (uintptr_t)data) {
            _GLFWwindow *window = _glfwWindowForId(r->window_id);
            if (r->callback) r->callback((GLFWwindow *)window, token, r->callback_data);
            remove_i_from_array(_glfw.wl.activation_requests.array, i, _glfw.wl.activation_requests.sz);
            break;
        }
    }
    xdg_activation_token_v1_destroy(xdg_token);
}


static const struct xdg_activation_token_v1_listener activation_token_listener = {
    .done = &activation_token_done,
};


static bool
get_activation_token(_GLFWwindow *window, uint32_t serial, GLFWactivationcallback cb, void *cb_data) {
#define fail(msg)                                        \
    {                                                    \
        _glfwInputError(GLFW_PLATFORM_ERROR, msg);       \
        if (cb) cb((GLFWwindow *)window, NULL, cb_data); \
        return false;                                    \
    }
    if (_glfw.wl.xdg_activation_v1 == NULL) fail("Wayland: activation requests not supported by this Wayland compositor");
    struct xdg_activation_token_v1 *token = xdg_activation_v1_get_activation_token(_glfw.wl.xdg_activation_v1);
    if (token == NULL) fail("Wayland: failed to create activation request token");
    if (_glfw.wl.activation_requests.capacity < _glfw.wl.activation_requests.sz + 1) {
        _glfw.wl.activation_requests.capacity = MAX(64u, _glfw.wl.activation_requests.capacity * 2);
        _glfw.wl.activation_requests.array =
            realloc(_glfw.wl.activation_requests.array, _glfw.wl.activation_requests.capacity * sizeof(_glfw.wl.activation_requests.array[0]));
        if (!_glfw.wl.activation_requests.array) {
            _glfw.wl.activation_requests.capacity = 0;
            fail("Wayland: Out of memory while allocation activation request");
        }
    }
    glfw_wl_xdg_activation_request *r = _glfw.wl.activation_requests.array + _glfw.wl.activation_requests.sz++;
    memset(r, 0, sizeof(*r));
    static uintptr_t rq = 0;
    r->window_id = window->id;
    r->callback = cb;
    r->callback_data = cb_data;
    r->request_id = ++rq;
    r->token = token;
    if (serial != 0) xdg_activation_token_v1_set_serial(token, serial, _glfw.wl.seat);

    xdg_activation_token_v1_set_surface(token, window->wl.surface);
    xdg_activation_token_v1_add_listener(token, &activation_token_listener, (void *)r->request_id);
    xdg_activation_token_v1_commit(token);
    return true;
#undef fail
}

static void
convert_glfw_image_to_wayland_image(const GLFWimage *image, unsigned char *target) {
    // convert RGBA non-premultiplied to ARGB pre-multiplied
    unsigned char *source = (unsigned char *)image->pixels;
    for (int i = 0; i < image->width * image->height; i++, source += 4) {
        unsigned int alpha = source[3];
        *target++ = (unsigned char)((source[2] * alpha) / 255);
        *target++ = (unsigned char)((source[1] * alpha) / 255);
        *target++ = (unsigned char)((source[0] * alpha) / 255);
        *target++ = (unsigned char)alpha;
    }
}

static struct wl_buffer *
createShmBuffer(const GLFWimage *image, bool is_opaque, bool init_data) {
    struct wl_shm_pool *pool;
    struct wl_buffer *buffer;
    int stride = image->width * 4;
    int length = image->width * image->height * 4;
    void *data;
    int fd;

    fd = createAnonymousFile(length);
    if (fd < 0) {
        _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland: Creating a buffer file for %d B failed: %s", length, strerror(errno));
        return NULL;
    }

    data = mmap(NULL, length, PROT_READ | PROT_WRITE, MAP_SHARED, fd, 0);
    if (data == MAP_FAILED) {
        _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland: mmap failed: %s", strerror(errno));
        close(fd);
        return NULL;
    }

    pool = wl_shm_create_pool(_glfw.wl.shm, fd, length);

    close(fd);
    if (init_data) convert_glfw_image_to_wayland_image(image, data);

    buffer = wl_shm_pool_create_buffer(pool, 0, image->width, image->height, stride, is_opaque ? WL_SHM_FORMAT_XRGB8888 : WL_SHM_FORMAT_ARGB8888);
    munmap(data, length);
    wl_shm_pool_destroy(pool);

    return buffer;
}

wayland_cursor_shape
glfw_cursor_shape_to_wayland_cursor_shape(GLFWCursorShape g) {
    wayland_cursor_shape ans = {-1, ""};
#define C(g, w)        \
    case g:            \
        ans.which = w; \
        ans.name = #w; \
        return ans;
    switch (g) {
        /* start glfw to wayland mapping (auto generated by gen-key-constants.py do not edit) */
        C(GLFW_DEFAULT_CURSOR, WP_CURSOR_SHAPE_DEVICE_V1_SHAPE_DEFAULT);
        C(GLFW_TEXT_CURSOR, WP_CURSOR_SHAPE_DEVICE_V1_SHAPE_TEXT);
        C(GLFW_POINTER_CURSOR, WP_CURSOR_SHAPE_DEVICE_V1_SHAPE_POINTER);
        C(GLFW_HELP_CURSOR, WP_CURSOR_SHAPE_DEVICE_V1_SHAPE_HELP);
        C(GLFW_WAIT_CURSOR, WP_CURSOR_SHAPE_DEVICE_V1_SHAPE_WAIT);
        C(GLFW_PROGRESS_CURSOR, WP_CURSOR_SHAPE_DEVICE_V1_SHAPE_PROGRESS);
        C(GLFW_CROSSHAIR_CURSOR, WP_CURSOR_SHAPE_DEVICE_V1_SHAPE_CROSSHAIR);
        C(GLFW_CELL_CURSOR, WP_CURSOR_SHAPE_DEVICE_V1_SHAPE_CELL);
        C(GLFW_VERTICAL_TEXT_CURSOR, WP_CURSOR_SHAPE_DEVICE_V1_SHAPE_VERTICAL_TEXT);
        C(GLFW_MOVE_CURSOR, WP_CURSOR_SHAPE_DEVICE_V1_SHAPE_MOVE);
        C(GLFW_E_RESIZE_CURSOR, WP_CURSOR_SHAPE_DEVICE_V1_SHAPE_E_RESIZE);
        C(GLFW_NE_RESIZE_CURSOR, WP_CURSOR_SHAPE_DEVICE_V1_SHAPE_NE_RESIZE);
        C(GLFW_NW_RESIZE_CURSOR, WP_CURSOR_SHAPE_DEVICE_V1_SHAPE_NW_RESIZE);
        C(GLFW_N_RESIZE_CURSOR, WP_CURSOR_SHAPE_DEVICE_V1_SHAPE_N_RESIZE);
        C(GLFW_SE_RESIZE_CURSOR, WP_CURSOR_SHAPE_DEVICE_V1_SHAPE_SE_RESIZE);
        C(GLFW_SW_RESIZE_CURSOR, WP_CURSOR_SHAPE_DEVICE_V1_SHAPE_SW_RESIZE);
        C(GLFW_S_RESIZE_CURSOR, WP_CURSOR_SHAPE_DEVICE_V1_SHAPE_S_RESIZE);
        C(GLFW_W_RESIZE_CURSOR, WP_CURSOR_SHAPE_DEVICE_V1_SHAPE_W_RESIZE);
        C(GLFW_EW_RESIZE_CURSOR, WP_CURSOR_SHAPE_DEVICE_V1_SHAPE_EW_RESIZE);
        C(GLFW_NS_RESIZE_CURSOR, WP_CURSOR_SHAPE_DEVICE_V1_SHAPE_NS_RESIZE);
        C(GLFW_NESW_RESIZE_CURSOR, WP_CURSOR_SHAPE_DEVICE_V1_SHAPE_NESW_RESIZE);
        C(GLFW_NWSE_RESIZE_CURSOR, WP_CURSOR_SHAPE_DEVICE_V1_SHAPE_NWSE_RESIZE);
        C(GLFW_ZOOM_IN_CURSOR, WP_CURSOR_SHAPE_DEVICE_V1_SHAPE_ZOOM_IN);
        C(GLFW_ZOOM_OUT_CURSOR, WP_CURSOR_SHAPE_DEVICE_V1_SHAPE_ZOOM_OUT);
        C(GLFW_ALIAS_CURSOR, WP_CURSOR_SHAPE_DEVICE_V1_SHAPE_ALIAS);
        C(GLFW_COPY_CURSOR, WP_CURSOR_SHAPE_DEVICE_V1_SHAPE_COPY);
        C(GLFW_NOT_ALLOWED_CURSOR, WP_CURSOR_SHAPE_DEVICE_V1_SHAPE_NOT_ALLOWED);
        C(GLFW_NO_DROP_CURSOR, WP_CURSOR_SHAPE_DEVICE_V1_SHAPE_NO_DROP);
        C(GLFW_GRAB_CURSOR, WP_CURSOR_SHAPE_DEVICE_V1_SHAPE_GRAB);
        C(GLFW_GRABBING_CURSOR, WP_CURSOR_SHAPE_DEVICE_V1_SHAPE_GRABBING);
            /* end glfw to wayland mapping */
        default: return ans;
    }
#undef C
}

static void
commit_window_surface(_GLFWwindow *window) {
    // debug("Window %llu surface committed\n", window->id); dont log as every frame request causes a surface commit
    wl_surface_commit(window->wl.surface);
}

static void
commit_window_surface_if_safe(_GLFWwindow *window) {
    // we only commit if the buffer attached to the surface is the correct size,
    // which means that at least one frame is drawn after resizeFramebuffer()
    if (!window->wl.waiting_for_swap_to_commit) commit_window_surface(window);
}

static void
set_cursor_surface(struct wl_surface *surface, int hotspot_x, int hotspot_y, const char *from_where) {
    debug("Calling wl_pointer_set_cursor in %s with surface: %p and serial: %u\n", from_where, (void *)surface, _glfw.wl.pointer_enter_serial);
    wl_pointer_set_cursor(_glfw.wl.pointer, _glfw.wl.pointer_enter_serial, surface, hotspot_x, hotspot_y);
}

static void
setCursorImage(_GLFWwindow *window, bool on_theme_change) {
    _GLFWcursorWayland defaultCursor = {.shape = GLFW_DEFAULT_CURSOR};
    _GLFWcursorWayland *cursorWayland = window->cursor ? &window->cursor->wl : &defaultCursor;
    if (_glfw.wl.wp_cursor_shape_device_v1) {
        wayland_cursor_shape s = glfw_cursor_shape_to_wayland_cursor_shape(cursorWayland->shape);
        if (s.which > -1) {
            debug("Changing cursor shape to: %s with serial: %u\n", s.name, _glfw.wl.pointer_enter_serial);
            wp_cursor_shape_device_v1_set_shape(_glfw.wl.wp_cursor_shape_device_v1, _glfw.wl.pointer_enter_serial, (uint32_t)s.which);
            return;
        }
    }
    struct wl_cursor_image *image = NULL;
    struct wl_buffer *buffer = NULL;
    struct wl_surface *surface = _glfw.wl.cursorSurface;
    const int scale = _glfwWaylandIntegerWindowScale(window);
    if (!_glfw.wl.pointer) return;

    if (cursorWayland->scale < 0) {
        buffer = cursorWayland->buffer;
        toggleTimer(&_glfw.wl.eventLoopData, _glfw.wl.cursorAnimationTimer, 0);
    } else {
        if (on_theme_change || cursorWayland->scale != scale) {
            struct wl_cursor *newCursor = NULL;
            struct wl_cursor_theme *theme = glfw_wlc_theme_for_scale(scale);
            if (theme) newCursor = _glfwLoadCursor(cursorWayland->shape, theme);
            if (newCursor != NULL) {
                cursorWayland->cursor = newCursor;
                cursorWayland->scale = scale;
                cursorWayland->currentImage = 0;
            } else {
                _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland: late cursor load failed; proceeding with existing cursor");
            }
        }
        if (!cursorWayland->cursor || !cursorWayland->cursor->image_count || !cursorWayland->cursor->images) return;
        if (cursorWayland->currentImage >= cursorWayland->cursor->image_count) cursorWayland->currentImage = 0;
        image = cursorWayland->cursor->images[cursorWayland->currentImage];
        if (!image) image = cursorWayland->cursor->images[0];
        if (!image) return;
        buffer = wl_cursor_image_get_buffer(image);
        if (image->delay && window->cursor) {
            changeTimerInterval(&_glfw.wl.eventLoopData, _glfw.wl.cursorAnimationTimer, ms_to_monotonic_t(image->delay));
            toggleTimer(&_glfw.wl.eventLoopData, _glfw.wl.cursorAnimationTimer, 1);
        } else {
            toggleTimer(&_glfw.wl.eventLoopData, _glfw.wl.cursorAnimationTimer, 0);
        }

        if (!buffer) return;

        cursorWayland->width = image->width;
        cursorWayland->height = image->height;
        cursorWayland->xhot = image->hotspot_x;
        cursorWayland->yhot = image->hotspot_y;
    }

    set_cursor_surface(surface, cursorWayland->xhot / scale, cursorWayland->yhot / scale, "setCursorImage");
    wl_surface_set_buffer_scale(surface, scale);
    wl_surface_attach(surface, buffer, 0, 0);
    wl_surface_damage(surface, 0, 0, cursorWayland->width, cursorWayland->height);
    wl_surface_commit(surface);
}


static bool
checkScaleChange(_GLFWwindow *window) {
    if (window->wl.expect_scale_from_compositor) return false;
    unsigned int scale = 1, monitorScale;
    int i;

    // Check if we will be able to set the buffer scale or not.
    if (_glfw.wl.compositorVersion < 3) return false;

    // Get the scale factor from the highest scale monitor that this window is on
    for (i = 0; i < window->wl.monitorsCount; ++i) {
        monitorScale = window->wl.monitors[i]->wl.scale;
        if (scale < monitorScale) scale = monitorScale;
    }
    if (window->wl.monitorsCount < 1 && _glfw.monitorCount > 0) {
        // The window has not yet been assigned to any monitors, use the primary monitor
        _GLFWmonitor *m = _glfw.monitors[0];
        if (m && m->wl.scale > (int)scale) scale = m->wl.scale;
    }

    // Only change the framebuffer size if the scale changed.
    if (scale != window->wl.integer_scale.deduced && !window->wl.fractional_scale) {
        window->wl.integer_scale.deduced = scale;
        setCursorImage(window, false);
        return true;
    }
    if (window->wl.monitorsCount > 0 && !window->wl.initial_scale_notified) {
        window->wl.initial_scale_notified = true;
        return true;
    }
    return false;
}

static void
update_regions(_GLFWwindow *window) {
    if (!window->wl.transparent) {
        struct wl_region *region = wl_compositor_create_region(_glfw.wl.compositor);
        if (!region) return;
        wl_region_add(region, 0, 0, window->wl.width, window->wl.height);
        // Makes the surface considered as XRGB instead of ARGB.
        wl_surface_set_opaque_region(window->wl.surface, region);
        wl_region_destroy(region);
    }
    // Set blur region
    if (_glfw.wl.ext_background_effect_manager_v1) {
        if (window->wl.has_blur && (_glfw.wl.ext_background_effect_capabilities & EXT_BACKGROUND_EFFECT_MANAGER_V1_CAPABILITY_BLUR)) {
            if (!window->wl.ext_background_effect_surface_v1)
                window->wl.ext_background_effect_surface_v1 =
                    ext_background_effect_manager_v1_get_background_effect(_glfw.wl.ext_background_effect_manager_v1, window->wl.surface);
            if (window->wl.ext_background_effect_surface_v1) {
                struct wl_region *region = wl_compositor_create_region(_glfw.wl.compositor);
                if (region) {
                    wl_region_add(region, 0, 0, window->wl.width, window->wl.height);
                    ext_background_effect_surface_v1_set_blur_region(window->wl.ext_background_effect_surface_v1, region);
                    wl_region_destroy(region);
                }
            }
        } else {
            if (window->wl.ext_background_effect_surface_v1) {
                ext_background_effect_surface_v1_set_blur_region(window->wl.ext_background_effect_surface_v1, NULL);
            }
        }
    } else if (_glfw.wl.org_kde_kwin_blur_manager) {
        if (window->wl.has_blur) {
            if (!window->wl.org_kde_kwin_blur)
                window->wl.org_kde_kwin_blur = org_kde_kwin_blur_manager_create(_glfw.wl.org_kde_kwin_blur_manager, window->wl.surface);
            if (window->wl.org_kde_kwin_blur) {
                // NULL means entire window
                org_kde_kwin_blur_set_region(window->wl.org_kde_kwin_blur, NULL);
                org_kde_kwin_blur_commit(window->wl.org_kde_kwin_blur);
            }
        } else {
            org_kde_kwin_blur_manager_unset(_glfw.wl.org_kde_kwin_blur_manager, window->wl.surface);
            if (window->wl.org_kde_kwin_blur) {
                org_kde_kwin_blur_release(window->wl.org_kde_kwin_blur);
                window->wl.org_kde_kwin_blur = NULL;
            }
        }
    }
}

int
_glfwWaylandIntegerWindowScale(_GLFWwindow *window) {
    int ans = (window->wl.integer_scale.preferred) ? window->wl.integer_scale.preferred : window->wl.integer_scale.deduced;
    if (ans < 1) ans = 1;
    return ans;
}

double
_glfwWaylandWindowScale(_GLFWwindow *window) {
    double ans = _glfwWaylandIntegerWindowScale(window);
    if (window->wl.fractional_scale) ans = window->wl.fractional_scale / 120.;
    return ans;
}

static void
wait_for_swap_to_commit(_GLFWwindow *window) {
    window->wl.waiting_for_swap_to_commit = true;
    debug("Waiting for swap to commit Wayland surface for window: %llu\n", window->id);
}

static void
resizeFramebuffer(_GLFWwindow *window) {
    double scale = _glfwWaylandWindowScale(window);
    int scaled_width = (int)round(window->wl.width * scale);
    int scaled_height = (int)round(window->wl.height * scale);
    debug(
        "Resizing framebuffer of window: %llu to: %dx%d window size: %dx%d at scale: %.3f\n",
        window->id,
        scaled_width,
        scaled_height,
        window->wl.width,
        window->wl.height,
        scale);
    update_regions(window);
    wait_for_swap_to_commit(window);
    // The GPU driver resizes its buffers in response to this
    _glfwInputFramebufferSize(window, scaled_width, scaled_height);
}

void
_glfwWaylandAfterBufferSwap(_GLFWwindow *window) {
    if (window->wl.temp_buffer_used_during_window_creation) {
        wl_buffer_destroy(window->wl.temp_buffer_used_during_window_creation);
        window->wl.temp_buffer_used_during_window_creation = NULL;
    }
    if (window->wl.waiting_for_swap_to_commit) {
        debug("Window %llu swapped committing surface\n", window->id);
        window->wl.waiting_for_swap_to_commit = false;
        // this is not really needed, since I think eglSwapBuffers() calls wl_surface_commit()
        // but lets be safe. See https://gitlab.freedesktop.org/mesa/mesa/-/blob/main/src/egl/drivers/dri2/platform_wayland.c#L1510
        commit_window_surface(window);
    }
}

static const char *
clipboard_mime_prefix(void) {
    static char buf[256] = {0};
    if (buf[0] == 0) { snprintf(buf, sizeof(buf), "application/glfw+clipboard-%d-%lld-", getpid(), (long long)monotonic_start_time); }
    return buf;
}

static bool
is_our_clipboard_mime(const char *mime) {
    const char *prefix = clipboard_mime_prefix();
    return strncmp(mime, prefix, strlen(prefix)) == 0;
}

static void
update_copy_mime(GLFWClipboardType t) {
    static uint64_t copy_id = 0;
    copy_id++;
    const char *prefix = clipboard_mime_prefix();
    char *buf = (t == GLFW_CLIPBOARD) ? _glfw.wl.clipboard_copy_mime : _glfw.wl.primary_selection_copy_mime;
    snprintf(buf, sizeof(_glfw.wl.clipboard_copy_mime), "%s%llu", prefix, (unsigned long long)copy_id);
}

static GLFWwaylandinitialsizefun initial_window_size_callback = NULL;

GLFWAPI void
glfwWaylandSetInitialWindowSizeCallback(GLFWwaylandinitialsizefun callback) {
    initial_window_size_callback = callback;
}

static void
maybe_recompute_initial_window_size(_GLFWwindow *window) {
    // Before the initial window is mapped, the compositor tells us the real
    // (possibly fractional) scale. For sizes specified in cells this changes
    // the correct logical window size, because cell metrics are not a linear
    // function of scale (integer-pixel rounding). Ask the embedder to recompute
    // the logical size now, while the window is still unmapped, so it is mapped
    // at the right size and the compositor's authoritative configure agrees.
    if (window->wl.window_fully_created) return;
    if (!initial_window_size_callback) return;
    if (!window->wl.xdg.toplevel) return;                     // only ordinary toplevels have cell-based sizes
    if (window->wl.layer_shell.zwlr_layer_surface_v1) return; // layer-shell surfaces size themselves
    double scale = _glfwWaylandWindowScale(window);
    int w = window->wl.width, h = window->wl.height;
    initial_window_size_callback((GLFWwindow *)window, (float)scale, (float)scale, &w, &h);
    if (w > 0 && h > 0 && (w != window->wl.width || h != window->wl.height)) {
        debug("Recomputed initial size of window %llu for scale %.3f: %dx%d -> %dx%d\n", window->id, scale, window->wl.width, window->wl.height, w, h);
        window->wl.width = w;
        window->wl.height = h;
        window->wl.user_requested_content_size.width = w;
        window->wl.user_requested_content_size.height = h;
        update_regions(window);
    }
}

static void
apply_scale_changes(_GLFWwindow *window, bool resize_framebuffer, bool update_csd) {
    maybe_recompute_initial_window_size(window);
    double scale = _glfwWaylandWindowScale(window);
    if (resize_framebuffer) resizeFramebuffer(window);
    _glfwInputWindowContentScale(window, (float)scale, (float)scale);
    if (update_csd) csd_set_visible(window, csd_should_window_be_decorated(window)); // resize the csd iff the window currently has CSD
    int buffer_scale = window->wl.fractional_scale ? 1 : (int)scale;
    wl_surface_set_buffer_scale(window->wl.surface, buffer_scale);
}

static bool
dispatchChangesAfterConfigure(_GLFWwindow *window, int32_t width, int32_t height) {
    bool size_changed = width != window->wl.width || height != window->wl.height;
    bool scale_changed = checkScaleChange(window);

    if (size_changed) {
        _glfwInputWindowSize(window, width, height);
        window->wl.width = width;
        window->wl.height = height;
        resizeFramebuffer(window);
    }

    if (scale_changed) {
        debug("Scale changed to %.3f in dispatchChangesAfterConfigure for window: %llu\n", _glfwWaylandWindowScale(window), window->id);
        apply_scale_changes(window, !size_changed, false);
    }

    _glfwInputWindowDamage(window);

    return size_changed || scale_changed;
}

static void
inform_compositor_of_window_geometry(_GLFWwindow *window, const char *event) {
#define geometry window->wl.decorations.geometry
    debug(
        "Setting window %llu \"visible area\" geometry in %s event: x=%d y=%d %dx%d viewport: %dx%d\n",
        window->id,
        event,
        geometry.x,
        geometry.y,
        geometry.width,
        geometry.height,
        window->wl.width,
        window->wl.height);
    // Layer-shell surfaces have no xdg_surface; geometry is managed via the
    // layer surface, so skip the xdg call to avoid a NULL proxy dereference.
    if (window->wl.xdg.surface) xdg_surface_set_window_geometry(window->wl.xdg.surface, geometry.x, geometry.y, geometry.width, geometry.height);
    if (window->wl.wp_viewport) wp_viewport_set_destination(window->wl.wp_viewport, window->wl.width, window->wl.height);
#undef geometry
}


static void
xdgDecorationHandleConfigure(void *data, struct zxdg_toplevel_decoration_v1 *decoration UNUSED, uint32_t mode) {
    _GLFWwindow *window = data;
    window->wl.pending.decoration_mode = mode;
    window->wl.pending_state |= PENDING_STATE_DECORATION;
    debug(
        "XDG decoration configure event received for window %llu: has_server_side_decorations: %d\n",
        window->id,
        (mode == ZXDG_TOPLEVEL_DECORATION_V1_MODE_SERVER_SIDE));
}

static const struct zxdg_toplevel_decoration_v1_listener xdgDecorationListener = {
    xdgDecorationHandleConfigure,
};

void
_glfwWaylandKeyboardFocusChanged(id_type window_id) {
    // The focus callbacks run before this can run arbitrary code, including
    // closing the window, so look it up again
    _GLFWwindow *window = _glfwWindowForId(window_id);
    if (window && window->wl.visible && csd_handle_focus_change(window)) commit_window_surface_if_safe(window);
}

void
_glfwWaylandSurfaceOutputsChanged(_GLFWwindow *window) {
    // A pending frame callback may never be answered when the output the
    // surface was on goes away, see https://github.com/kovidgoyal/kitty/issues/10329
    // so treat output changes as a frame event, the client will request a new
    // frame callback after it next renders. This must not be done on a timer
    // since compositors legitimately withhold frame callbacks for occluded
    // windows and destroying the proxy does not cancel the callback in the
    // compositor, so repeated requests accumulate till the compositor
    // disconnects us. See https://github.com/kovidgoyal/kitty/issues/10597
    if (!window->wl.frameCallbackData.current_wl_callback) return;
    wl_callback_destroy(window->wl.frameCallbackData.current_wl_callback);
    window->wl.frameCallbackData.current_wl_callback = NULL;
    if (window->wl.frameCallbackData.callback) window->wl.frameCallbackData.callback(window->wl.frameCallbackData.id);
}

static void
surfaceHandleEnter(void *data, struct wl_surface *surface UNUSED, struct wl_output *output) {
    _GLFWwindow *window = data;
    // output is NULL when the wl_output global it refers to was removed before
    // this event was dispatched. Wayland delivers destroyed objects as NULL even
    // for arguments declared non-nullable, so this must be handled.
    // See https://wayland.freedesktop.org/docs/html/apc.html
    if (!output) return;
    _GLFWmonitor *monitor = wl_output_get_user_data(output);
    // never store NULL in window->wl.monitors as checkScaleChange() dereferences
    // every entry unconditionally
    if (!monitor) return;

    if (window->wl.monitorsCount + 1 > window->wl.monitorsSize) {
        ++window->wl.monitorsSize;
        window->wl.monitors = realloc(window->wl.monitors, window->wl.monitorsSize * sizeof(_GLFWmonitor *));
    }

    window->wl.monitors[window->wl.monitorsCount++] = monitor;
    _glfwWaylandSurfaceOutputsChanged(window);

    if (checkScaleChange(window)) {
        debug("Scale changed to %.3f for window %llu in surfaceHandleEnter\n", _glfwWaylandWindowScale(window), window->id);
        apply_scale_changes(window, true, true);
    }
}

static void
surfaceHandleLeave(void *data, struct wl_surface *surface UNUSED, struct wl_output *output) {
    _GLFWwindow *window = data;
    // output is NULL when the wl_output global it refers to was removed before
    // this event was dispatched, see the comment in surfaceHandleEnter(). In that
    // case registryHandleGlobalRemove() has already dropped the monitor from
    // window->wl.monitors, so there is nothing left to do here.
    if (!output) return;
    _GLFWmonitor *monitor = wl_output_get_user_data(output);
    if (!monitor) return;

    for (int i = window->wl.monitorsCount - 1; i >= 0; i--) {
        if (window->wl.monitors[i] == monitor) { remove_i_from_array(window->wl.monitors, i, window->wl.monitorsCount); }
    }
    _glfwWaylandSurfaceOutputsChanged(window);

    if (checkScaleChange(window)) {
        debug("Scale changed to %.3f for window %llu in surfaceHandleLeave\n", _glfwWaylandWindowScale(window), window->id);
        apply_scale_changes(window, true, true);
    }
}

#ifdef WL_SURFACE_PREFERRED_BUFFER_SCALE_SINCE_VERSION
static void
surface_preferred_buffer_scale(void *data, struct wl_surface *surface UNUSED, int32_t scale) {
    _GLFWwindow *window = data;
    window->wl.once.preferred_scale_received = true;
    if ((int)window->wl.integer_scale.preferred == scale && window->wl.window_fully_created) return;
    debug("Preferred integer buffer scale changed to: %d for window %llu\n", scale, window->id);
    window->wl.integer_scale.preferred = scale;
    window->wl.window_fully_created = window->wl.once.surface_configured;
    if (!window->wl.fractional_scale) apply_scale_changes(window, true, true);
}

static void
surface_preferred_buffer_transform(void *data, struct wl_surface *surface, uint32_t transform) {
    (void)data;
    (void)surface;
    (void)transform;
}
#endif


static const struct wl_surface_listener surfaceListener = {
    .enter = surfaceHandleEnter,
    .leave = surfaceHandleLeave,
#ifdef WL_SURFACE_PREFERRED_BUFFER_SCALE_SINCE_VERSION
    .preferred_buffer_scale = &surface_preferred_buffer_scale,
    .preferred_buffer_transform = &surface_preferred_buffer_transform,
#endif
};

static void
fractional_scale_preferred_scale(void *data, struct wp_fractional_scale_v1 *wp_fractional_scale_v1 UNUSED, uint32_t scale) {
    _GLFWwindow *window = data;
    window->wl.once.fractional_scale_received = true;
    if (scale == window->wl.fractional_scale && window->wl.window_fully_created) return;
    debug("Fractional scale requested: %u/120 = %.2f for window %llu\n", scale, scale / 120., window->id);
    window->wl.fractional_scale = scale;
    // niri and up-to-date mutter and up-to-date kwin all send the fractional
    // scale before configure (as of Jan 2025). sway as of 1.10 and Hyprland send it after configure.
    // https://github.com/hyprwm/Hyprland/issues/9126
    // labwc doesnt support preferred buffer scale and seems to send only a
    // single fraction scale event before configure https://github.com/kovidgoyal/kitty/issues/7540
    window->wl.window_fully_created = window->wl.once.surface_configured;
    apply_scale_changes(window, true, true);
}

static const struct wp_fractional_scale_v1_listener fractional_scale_listener = {
    .preferred_scale = &fractional_scale_preferred_scale,
};

static bool
create_surface(_GLFWwindow *window, const _GLFWwndconfig *wndconfig) {
    window->wl.surface = wl_compositor_create_surface(_glfw.wl.compositor);
    if (!window->wl.surface) return false;
    wl_surface_add_listener(window->wl.surface, &surfaceListener, window);
    wl_surface_set_user_data(window->wl.surface, window);

    // If we already have been notified of the primary monitor scale, assume
    // the window will be created on it and so avoid a rescale roundtrip in the common
    // case of the window being shown on the primary monitor or all monitors having the same scale.
    // If you change this also change get_window_content_scale() in the kitty code.
    GLFWmonitor *monitor = glfwGetPrimaryMonitor();
    float xscale = 1.0, yscale = 1.0;
    int scale = 1;
    if (monitor) {
        glfwGetMonitorContentScale(monitor, &xscale, &yscale);
        // see wl_monitor.c xscale is always == yscale
        if (xscale <= 0.0001 || xscale != xscale || xscale >= 24) xscale = 1.0;
        if (xscale > 1) scale = (int)xscale;
    }
    window->wl.expect_scale_from_compositor = _glfw.wl.has_preferred_buffer_scale;
    if (_glfw.wl.wp_fractional_scale_manager_v1 && _glfw.wl.wp_viewporter) {
        window->wl.wp_fractional_scale_v1 = wp_fractional_scale_manager_v1_get_fractional_scale(_glfw.wl.wp_fractional_scale_manager_v1, window->wl.surface);
        if (window->wl.wp_fractional_scale_v1) {
            window->wl.wp_viewport = wp_viewporter_get_viewport(_glfw.wl.wp_viewporter, window->wl.surface);
            if (window->wl.wp_viewport) {
                wp_fractional_scale_v1_add_listener(window->wl.wp_fractional_scale_v1, &fractional_scale_listener, window);
                window->wl.expect_scale_from_compositor = true;
            }
        }
    }
    window->wl.window_fully_created = !window->wl.expect_scale_from_compositor;
    if ((_glfw.wl.ext_background_effect_manager_v1 || _glfw.wl.org_kde_kwin_blur_manager) && wndconfig->blur_radius > 0)
        _glfwPlatformSetWindowBlur(window, wndconfig->blur_radius);

    window->wl.integer_scale.deduced = scale;
    if (_glfw.wl.has_preferred_buffer_scale) {
        scale = 1;
        window->wl.integer_scale.preferred = 1;
    }

    debug("Creating window %llu at size: %dx%d and scale %d\n", window->id, wndconfig->width, wndconfig->height, scale);
    window->wl.width = wndconfig->width;
    window->wl.height = wndconfig->height;
    window->wl.user_requested_content_size.width = wndconfig->width;
    window->wl.user_requested_content_size.height = wndconfig->height;


    update_regions(window);

    wl_surface_set_buffer_scale(window->wl.surface, scale);
    if (_glfw.keyboard_grabbed) inhibit_shortcuts_for(window, true);
    return true;
}

static void
setFullscreen(_GLFWwindow *window, _GLFWmonitor *monitor, bool on) {
    if (!window->wl.xdg.toplevel) return;
    if (!window->wl.wm_capabilities.fullscreen) {
        _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland compositor does not support fullscreen");
        return;
    }
    if (on) xdg_toplevel_set_fullscreen(window->wl.xdg.toplevel, monitor ? monitor->wl.output : NULL);
    else xdg_toplevel_unset_fullscreen(window->wl.xdg.toplevel);
}


bool
_glfwPlatformIsFullscreen(_GLFWwindow *window, unsigned int flags UNUSED) {
    return window->wl.current.toplevel_states & TOPLEVEL_STATE_FULLSCREEN;
}

bool
_glfwPlatformToggleFullscreen(_GLFWwindow *window, unsigned int flags UNUSED) {
    bool already_fullscreen = _glfwPlatformIsFullscreen(window, flags);
    setFullscreen(window, NULL, !already_fullscreen);
    return !already_fullscreen;
}

static void
report_live_resize(_GLFWwindow *w, bool started) {
    // disabled as mutter, for instance, does not send a configure event when the user stops resizing (aka releases the mouse button)
    if (false) _glfwInputLiveResize(w, started);
}

static void
xdgToplevelHandleConfigure(void *data, struct xdg_toplevel *toplevel UNUSED, int32_t width, int32_t height, struct wl_array *states) {
    _GLFWwindow *window = data;
    float aspectRatio;
    float targetRatio;
    enum xdg_toplevel_state *state;
    uint32_t new_states = 0;
    debug("XDG top-level configure event for window %llu: size: %dx%d states: ", window->id, width, height);

    wl_array_for_each(state, states) {
        switch (*state) {
#define C(x)              \
    case XDG_##x:         \
        new_states |= x;  \
        debug("%s ", #x); \
        break
            C(TOPLEVEL_STATE_RESIZING);
            C(TOPLEVEL_STATE_MAXIMIZED);
            C(TOPLEVEL_STATE_FULLSCREEN);
            C(TOPLEVEL_STATE_ACTIVATED);
            C(TOPLEVEL_STATE_TILED_LEFT);
            C(TOPLEVEL_STATE_TILED_RIGHT);
            C(TOPLEVEL_STATE_TILED_TOP);
            C(TOPLEVEL_STATE_TILED_BOTTOM);
#ifdef XDG_TOPLEVEL_STATE_SUSPENDED_SINCE_VERSION
            C(TOPLEVEL_STATE_SUSPENDED);
#endif
#ifdef XDG_TOPLEVEL_STATE_CONSTRAINED_LEFT_SINCE_VERSION
            C(TOPLEVEL_STATE_CONSTRAINED_LEFT);
            C(TOPLEVEL_STATE_CONSTRAINED_RIGHT);
            C(TOPLEVEL_STATE_CONSTRAINED_TOP);
            C(TOPLEVEL_STATE_CONSTRAINED_BOTTOM);
#endif
#undef C
        }
    }
    debug("\n");
    if (new_states & TOPLEVEL_STATE_RESIZING) {
        if (width) window->wl.user_requested_content_size.width = width;
        if (height) window->wl.user_requested_content_size.height = height;
        if (!(window->wl.current.toplevel_states & TOPLEVEL_STATE_RESIZING)) report_live_resize(window, true);
    }
    if (width != 0 && height != 0) {
        if (!(new_states & TOPLEVEL_STATE_DOCKED)) {
            if (window->numer != GLFW_DONT_CARE && window->denom != GLFW_DONT_CARE) {
                aspectRatio = (float)width / (float)height;
                targetRatio = (float)window->numer / (float)window->denom;
                if (aspectRatio < targetRatio) height = (int32_t)((float)width / targetRatio);
                else if (aspectRatio > targetRatio) width = (int32_t)((float)height * targetRatio);
            }
        }
    }

    window->wl.pending.toplevel_states = new_states;
    window->wl.pending.width = width;
    window->wl.pending.height = height;
    window->wl.pending_state |= PENDING_STATE_TOPLEVEL;
}

static void
xdgToplevelHandleClose(void *data, struct xdg_toplevel *toplevel UNUSED) {
    _GLFWwindow *window = data;
    window->wl.window_fully_created = true;
    _glfwInputWindowCloseRequest(window);
}

#if defined(XDG_TOPLEVEL_WM_CAPABILITIES_SINCE_VERSION)
static void
xdg_toplevel_wm_capabilities(void *data, struct xdg_toplevel *xdg_toplevel UNUSED, struct wl_array *caps) {
    _GLFWwindow *window = data;
#define c (window->wl.wm_capabilities)
    memset(&c, 0, sizeof(c));

    enum xdg_toplevel_wm_capabilities *cap;
    wl_array_for_each(cap, caps) {
        switch (*cap) {
            case XDG_TOPLEVEL_WM_CAPABILITIES_MAXIMIZE: c.maximize = true; break;
            case XDG_TOPLEVEL_WM_CAPABILITIES_MINIMIZE: c.minimize = true; break;
            case XDG_TOPLEVEL_WM_CAPABILITIES_WINDOW_MENU: c.window_menu = true; break;
            case XDG_TOPLEVEL_WM_CAPABILITIES_FULLSCREEN: c.fullscreen = true; break;
        }
    }
    debug("Compositor top-level capabilities: maximize=%d minimize=%d window_menu=%d fullscreen=%d\n", c.maximize, c.minimize, c.window_menu, c.fullscreen);
#undef c
}
#endif

static void
xdg_toplevel_configure_bounds(void *data, struct xdg_toplevel *xdg_toplevel UNUSED, int32_t width, int32_t height) {
    _GLFWwindow *window = data;
    window->wl.xdg.top_level_bounds.width = width;
    window->wl.xdg.top_level_bounds.height = height;
    debug("Compositor set top-level bounds of: %dx%d for window %llu\n", width, height, window->id);
}

static const struct xdg_toplevel_listener xdgToplevelListener = {
    .configure = xdgToplevelHandleConfigure,
    .close = xdgToplevelHandleClose,
#ifdef XDG_TOPLEVEL_WM_CAPABILITIES_SINCE_VERSION
    .configure_bounds = xdg_toplevel_configure_bounds,
    .wm_capabilities = xdg_toplevel_wm_capabilities,
#endif
};

static void
update_fully_created_on_configure(_GLFWwindow *window) {
    // See fractional_scale_preferred_scale() for logic
    if (!window->wl.window_fully_created) {
        window->wl.window_fully_created = window->wl.once.fractional_scale_received;
        if (window->wl.window_fully_created) debug("Marked window as fully created in configure event\n");
    }
}

static void
apply_xdg_configure_changes(_GLFWwindow *window) {
    bool suspended_changed = false;
    if (window->wl.pending_state & PENDING_STATE_TOPLEVEL) {
        uint32_t new_states = window->wl.pending.toplevel_states;
        int width = window->wl.pending.width;
        int height = window->wl.pending.height;
        if (!window->wl.once.surface_configured) {
            window->swaps_disallowed = false;
            wait_for_swap_to_commit(window);
            window->wl.once.surface_configured = true;
            update_fully_created_on_configure(window);
        }

#ifdef XDG_TOPLEVEL_STATE_SUSPENDED_SINCE_VERSION
        suspended_changed = ((new_states & TOPLEVEL_STATE_SUSPENDED) != (window->wl.current.toplevel_states & TOPLEVEL_STATE_SUSPENDED));
#endif

        if (new_states != window->wl.current.toplevel_states || width != window->wl.current.width || height != window->wl.current.height) {
            bool live_resize_done = !(new_states & TOPLEVEL_STATE_RESIZING) && (window->wl.current.toplevel_states & TOPLEVEL_STATE_RESIZING);
            window->wl.current.toplevel_states = new_states;
            window->wl.current.width = width;
            window->wl.current.height = height;
            if (live_resize_done) report_live_resize(window, false);
        }
    }

    if (window->wl.pending_state & PENDING_STATE_DECORATION) {
        uint32_t mode = window->wl.pending.decoration_mode;
        bool has_server_side_decorations = (mode == ZXDG_TOPLEVEL_DECORATION_V1_MODE_SERVER_SIDE);
        // Force CSD when decorations are hidden or titlebar is hidden
        if (!window->decorated || window->wl.decorations.titlebar_hidden) has_server_side_decorations = false;
        window->wl.decorations.serverSide = has_server_side_decorations;
        window->wl.current.decoration_mode = mode;
    }

    if (window->wl.pending_state) {
        int width = window->wl.pending.width, height = window->wl.pending.height;
        csd_set_window_geometry(window, &width, &height);
        bool resized = dispatchChangesAfterConfigure(window, width, height);
        csd_set_visible(window, csd_should_window_be_decorated(window));
        debug("Final window %llu content size: %dx%d resized: %d\n", window->id, width, height, resized);
    }

    inform_compositor_of_window_geometry(window, "configure");
    commit_window_surface_if_safe(window);
    window->wl.pending_state = 0;
#ifdef XDG_TOPLEVEL_STATE_SUSPENDED_SINCE_VERSION
    if (suspended_changed) { _glfwInputWindowOcclusion(window, window->wl.current.toplevel_states & TOPLEVEL_STATE_SUSPENDED); }
#endif
}

typedef union pixel {
    struct {
        uint8_t blue, green, red, alpha;
    };
    uint32_t value;
} pixel;

static struct wl_buffer *
create_single_color_buffer(int width, int height, pixel color) {
    // convert to pre-multiplied alpha as that's what wayland wants
    if (width == 1 && height == 1 && _glfw.wl.wp_single_pixel_buffer_manager_v1) {
#define C(x) (uint32_t)(((double)((uint64_t)color.alpha * color.x * UINT32_MAX)) / (255 * 255))
        struct wl_buffer *ans = wp_single_pixel_buffer_manager_v1_create_u32_rgba_buffer(
            _glfw.wl.wp_single_pixel_buffer_manager_v1, C(red), C(green), C(blue), (uint32_t)((color.alpha / 255.) * UINT32_MAX));
#undef C
        if (!ans) _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland: failed to create single pixel buffer");
        return ans;
    }
    float alpha = color.alpha / 255.f;
    color.red = (uint8_t)(alpha * color.red);
    color.green = (uint8_t)(alpha * color.green);
    color.blue = (uint8_t)(alpha * color.blue);
    int shm_format = color.alpha == 0xff ? WL_SHM_FORMAT_XRGB8888 : WL_SHM_FORMAT_ARGB8888;
    const size_t size = (size_t)4 * width * height;
    int fd = createAnonymousFile(size);
    if (fd < 0) {
        _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland: failed to create anonymous file");
        return NULL;
    }
    uint32_t *shm_data = mmap(NULL, size, PROT_READ | PROT_WRITE, MAP_SHARED, fd, 0);
    if (shm_data == MAP_FAILED) {
        close(fd);
        _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland: failed to mmap anonymous file");
        return NULL;
    }
    if (color.value)
        for (size_t i = 0; i < size / 4; i++) shm_data[i] = color.value;
    else memset(shm_data, 0, size);
    struct wl_shm_pool *pool = wl_shm_create_pool(_glfw.wl.shm, fd, size);
    if (!pool) {
        close(fd);
        munmap(shm_data, size);
        _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland: failed to create wl_shm_pool of size: %zu", size);
        return NULL;
    }
    struct wl_buffer *buffer = wl_shm_pool_create_buffer(pool, 0, width, height, width * 4, shm_format);
    wl_shm_pool_destroy(pool);
    munmap(shm_data, size);
    close(fd);
    if (!buffer) {
        _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland: failed to create wl_buffer of size: %zu", size);
        return NULL;
    }
    return buffer;
}

static bool
attach_temp_buffer_during_window_creation(_GLFWwindow *window) {
    pixel color;
    color.value = _glfw.hints.window.wl.bgcolor;
    if (!window->wl.transparent) color.alpha = 0xff;
    else if (color.alpha == 0) color.value = 0; // fully transparent blends best with black and we can use memset

    if (window->wl.temp_buffer_used_during_window_creation) {
        wl_buffer_destroy(window->wl.temp_buffer_used_during_window_creation);
        window->wl.temp_buffer_used_during_window_creation = NULL;
    }
    int width, height;
    _glfwPlatformGetFramebufferSize(window, &width, &height);

    if (window->wl.wp_viewport) {
        window->wl.temp_buffer_used_during_window_creation = create_single_color_buffer(1, 1, color);
        wl_surface_set_buffer_scale(window->wl.surface, 1);
        wp_viewport_set_destination(window->wl.wp_viewport, window->wl.width, window->wl.height);
    } else {
        window->wl.temp_buffer_used_during_window_creation = create_single_color_buffer(width, height, color);
        wl_surface_set_buffer_scale(window->wl.surface, window->wl.fractional_scale ? 1 : _glfwWaylandIntegerWindowScale(window));
    }
    if (!window->wl.temp_buffer_used_during_window_creation) return false;
    wl_surface_attach(window->wl.surface, window->wl.temp_buffer_used_during_window_creation, 0, 0);
    debug(
        "Attached temp buffer during window %llu creation of size: %dx%d and rgba(%u, %u, %u, %u)\n",
        window->id,
        width,
        height,
        color.red,
        color.green,
        color.blue,
        color.alpha);
    commit_window_surface(window);
    return true;
}

static void
loop_till_window_fully_created(_GLFWwindow *window) {
    if (!window->wl.window_fully_created) {
        debug("Waiting for compositor to send fractional scale for window %llu\n", window->id);
        monotonic_t start = monotonic();
        while (!window->wl.window_fully_created && monotonic() - start < ms_to_monotonic_t(300)) {
            if (wl_display_roundtrip(_glfw.wl.display) == -1) { window->wl.window_fully_created = true; }
        }
        window->wl.window_fully_created = true;
    }
}

static void
xdgSurfaceHandleConfigure(void *data, struct xdg_surface *surface, uint32_t serial) {
    // The poorly documented pattern Wayland requires is:
    // 1) ack the configure,
    // 2) set the window geometry
    // 3) attach a new buffer of the correct size to the surface
    // 4) only then commit the surface.
    // buffer is attached only by eglSwapBuffers,
    // so we set a flag to not commit the surface till the next swapbuffers. Note that
    // wl_egl_window_resize() does not actually resize the buffer until the next draw call
    // or buffer state query.
    _GLFWwindow *window = data;
    xdg_surface_ack_configure(surface, serial);
    debug("XDG surface configure event received and acknowledged for window %llu\n", window->id);
    apply_xdg_configure_changes(window);
    if (!window->wl.window_fully_created) {
        if (!attach_temp_buffer_during_window_creation(window)) window->wl.window_fully_created = true;
    }
}

static const struct xdg_surface_listener xdgSurfaceListener = {xdgSurfaceHandleConfigure};

static void
setXdgDecorations(_GLFWwindow *window) {
    if (window->wl.xdg.decoration) {
        if (window->wl.decorations.titlebar_hidden) {
            window->wl.decorations.serverSide = false;
            zxdg_toplevel_decoration_v1_set_mode(window->wl.xdg.decoration, ZXDG_TOPLEVEL_DECORATION_V1_MODE_CLIENT_SIDE);
            csd_set_visible(window, csd_should_window_be_decorated(window));
        } else {
            window->wl.decorations.serverSide = true;
            zxdg_toplevel_decoration_v1_set_mode(
                window->wl.xdg.decoration, window->decorated ? ZXDG_TOPLEVEL_DECORATION_V1_MODE_SERVER_SIDE : ZXDG_TOPLEVEL_DECORATION_V1_MODE_CLIENT_SIDE);
        }
    } else {
        window->wl.decorations.serverSide = false;
        csd_set_visible(window, csd_should_window_be_decorated(window));
    }
}

void
_glfwPlatformSetWindowDecorated(_GLFWwindow *window, bool enabled UNUSED) {
    setXdgDecorations(window);
    inform_compositor_of_window_geometry(window, "SetWindowDecorated");
    commit_window_surface_if_safe(window);
}


static struct wl_output *
find_output_by_name(const char *name) {
    if (!name || !name[0]) return NULL;
    for (int i = 0; i < _glfw.monitorCount; i++) {
        _GLFWmonitor *m = _glfw.monitors[i];
        if (strcmp(m->name, name) == 0) return m->wl.output;
    }
    return NULL;
}

static enum zwlr_layer_shell_v1_layer
get_layer_shell_layer(const _GLFWwindow *window) {
    enum zwlr_layer_shell_v1_layer which_layer = ZWLR_LAYER_SHELL_V1_LAYER_BACKGROUND; // Default to background
    switch (window->wl.layer_shell.config.type) {
        case GLFW_LAYER_SHELL_BACKGROUND:
        case GLFW_LAYER_SHELL_NONE: break;
        case GLFW_LAYER_SHELL_PANEL: which_layer = ZWLR_LAYER_SHELL_V1_LAYER_BOTTOM; break;
        case GLFW_LAYER_SHELL_TOP: which_layer = ZWLR_LAYER_SHELL_V1_LAYER_TOP; break;
        case GLFW_LAYER_SHELL_OVERLAY: which_layer = ZWLR_LAYER_SHELL_V1_LAYER_OVERLAY; break;
    }
    return which_layer;
}

static void
layer_set_properties(const _GLFWwindow *window, bool during_creation, uint32_t width, uint32_t height) {
#define config window->wl.layer_shell.config
#define surface window->wl.layer_shell.zwlr_layer_surface_v1
    if (!surface) return; // cannot set properties till a surface is created
    enum zwlr_layer_surface_v1_anchor which_anchor =
        ZWLR_LAYER_SURFACE_V1_ANCHOR_TOP | ZWLR_LAYER_SURFACE_V1_ANCHOR_BOTTOM | ZWLR_LAYER_SURFACE_V1_ANCHOR_LEFT | ZWLR_LAYER_SURFACE_V1_ANCHOR_RIGHT;
    int exclusive_zone = config.requested_exclusive_zone;
    enum zwlr_layer_surface_v1_keyboard_interactivity focus_policy = ZWLR_LAYER_SURFACE_V1_KEYBOARD_INTERACTIVITY_NONE;
    switch (config.focus_policy) {
        case GLFW_FOCUS_NOT_ALLOWED: focus_policy = ZWLR_LAYER_SURFACE_V1_KEYBOARD_INTERACTIVITY_NONE; break;
        case GLFW_FOCUS_EXCLUSIVE: focus_policy = ZWLR_LAYER_SURFACE_V1_KEYBOARD_INTERACTIVITY_EXCLUSIVE; break;
        case GLFW_FOCUS_ON_DEMAND: focus_policy = ZWLR_LAYER_SURFACE_V1_KEYBOARD_INTERACTIVITY_ON_DEMAND; break;
    }
    int panel_width = 0, panel_height = 0;
    switch (config.type) {
        case GLFW_LAYER_SHELL_NONE: break;
        case GLFW_LAYER_SHELL_BACKGROUND: exclusive_zone = -1; break;
        case GLFW_LAYER_SHELL_TOP:
        case GLFW_LAYER_SHELL_OVERLAY:
        case GLFW_LAYER_SHELL_PANEL:
            switch (config.edge) {
                case GLFW_EDGE_TOP:
                    which_anchor = ZWLR_LAYER_SURFACE_V1_ANCHOR_TOP | ZWLR_LAYER_SURFACE_V1_ANCHOR_LEFT | ZWLR_LAYER_SURFACE_V1_ANCHOR_RIGHT;
                    panel_height = height;
                    if (!config.override_exclusive_zone) exclusive_zone = height;
                    break;
                case GLFW_EDGE_BOTTOM:
                    which_anchor = ZWLR_LAYER_SURFACE_V1_ANCHOR_BOTTOM | ZWLR_LAYER_SURFACE_V1_ANCHOR_LEFT | ZWLR_LAYER_SURFACE_V1_ANCHOR_RIGHT;
                    panel_height = height;
                    if (!config.override_exclusive_zone) exclusive_zone = height;
                    break;
                case GLFW_EDGE_LEFT:
                    which_anchor = ZWLR_LAYER_SURFACE_V1_ANCHOR_LEFT | ZWLR_LAYER_SURFACE_V1_ANCHOR_TOP | ZWLR_LAYER_SURFACE_V1_ANCHOR_BOTTOM;
                    panel_width = width;
                    if (!config.override_exclusive_zone) exclusive_zone = width;
                    break;
                case GLFW_EDGE_RIGHT:
                    which_anchor = ZWLR_LAYER_SURFACE_V1_ANCHOR_RIGHT | ZWLR_LAYER_SURFACE_V1_ANCHOR_TOP | ZWLR_LAYER_SURFACE_V1_ANCHOR_BOTTOM;
                    panel_width = width;
                    if (!config.override_exclusive_zone) exclusive_zone = width;
                    break;
                case GLFW_EDGE_CENTER: break;
                case GLFW_EDGE_CENTER_SIZED:
                    which_anchor = 0;
                    panel_width = width;
                    panel_height = height;
                    break;
                case GLFW_EDGE_NONE:
                    which_anchor = ZWLR_LAYER_SURFACE_V1_ANCHOR_LEFT | ZWLR_LAYER_SURFACE_V1_ANCHOR_TOP;
                    panel_width = width;
                    panel_height = height;
                    break;
            }
    }
    zwlr_layer_surface_v1_set_size(surface, panel_width, panel_height);
    debug("Compositor will be informed that layer size: %dx%d viewport: %dx%d at next surface commit\n", panel_width, panel_height, width, height);
    zwlr_layer_surface_v1_set_anchor(surface, which_anchor);
    zwlr_layer_surface_v1_set_exclusive_zone(surface, exclusive_zone);
    zwlr_layer_surface_v1_set_margin(
        surface, config.requested_top_margin, config.requested_right_margin, config.requested_bottom_margin, config.requested_left_margin);
    if (!during_creation) zwlr_layer_surface_v1_set_layer(surface, get_layer_shell_layer(window));
    zwlr_layer_surface_v1_set_keyboard_interactivity(surface, focus_policy);
#undef surface
#undef config
}

static void
calculate_layer_size(_GLFWwindow *window, uint32_t *width, uint32_t *height) {
    const GLFWLayerShellConfig *config = &window->wl.layer_shell.config;
    GLFWvidmode m = {0};
    if (window->wl.monitorsCount) _glfwPlatformGetVideoMode(window->wl.monitors[0], &m);
    int monitor_width = m.width, monitor_height = m.height;
    const int y_margin = config->requested_bottom_margin + config->requested_top_margin,
              x_margin = config->requested_left_margin + config->requested_right_margin;
    monitor_width = monitor_width > x_margin ? monitor_width - x_margin : 0;
    monitor_height = monitor_height > y_margin ? monitor_height - y_margin : 0;
    float xscale = (float)config->expected.xscale, yscale = (float)config->expected.yscale;
    if (window->wl.window_fully_created) _glfwPlatformGetWindowContentScale(window, &xscale, &yscale);
    unsigned cell_width, cell_height;
    double left_edge_spacing, top_edge_spacing, right_edge_spacing, bottom_edge_spacing;
    config->size_callback(
        (GLFWwindow *)window, xscale, yscale, &cell_width, &cell_height, &left_edge_spacing, &top_edge_spacing, &right_edge_spacing, &bottom_edge_spacing);
    double spacing_x = left_edge_spacing + right_edge_spacing;
    double spacing_y = top_edge_spacing + bottom_edge_spacing;
    if (config->type == GLFW_LAYER_SHELL_BACKGROUND) {
        if (!*width) *width = monitor_width;
        if (!*height) *height = monitor_height;
        return;
    }
    const unsigned xsz = config->x_size_in_pixels ? (unsigned)(config->x_size_in_pixels * xscale) : (cell_width * config->x_size_in_cells);
    const unsigned ysz = config->y_size_in_pixels ? (unsigned)(config->y_size_in_pixels * yscale) : (cell_height * config->y_size_in_cells);
    debug("Calculating layer shell window size at scale: %f cell_size: %u %u sz: %u %u\n", xscale, cell_width, cell_height, xsz, ysz);
    if (config->edge == GLFW_EDGE_LEFT || config->edge == GLFW_EDGE_RIGHT) {
        if (!*height) *height = monitor_height;
        double spacing = spacing_x;
        spacing += xsz / xscale;
        *width = (uint32_t)(1. + spacing);
    } else if (config->edge == GLFW_EDGE_TOP || config->edge == GLFW_EDGE_BOTTOM) {
        if (!*width) *width = monitor_width;
        double spacing = spacing_y;
        spacing += ysz / yscale;
        *height = (uint32_t)(1. + spacing);
    } else if (config->edge == GLFW_EDGE_CENTER) {
        if (!*width) *width = monitor_width;
        if (!*height) *height = monitor_height;
    } else {
        spacing_x += xsz / xscale;
        spacing_y += ysz / yscale;
        *width = (uint32_t)(1. + spacing_x);
        *height = (uint32_t)(1. + spacing_y);
    }
}

static void
layer_surface_handle_configure(void *data, struct zwlr_layer_surface_v1 *surface, uint32_t serial, uint32_t width, uint32_t height) {
    debug("Layer shell configure event: width: %u height: %u\n", width, height);
    _GLFWwindow *window = data;
    if (!window->wl.once.surface_configured) {
        window->swaps_disallowed = false;
        wait_for_swap_to_commit(window);
        window->wl.once.surface_configured = true;
        update_fully_created_on_configure(window);
    }
    calculate_layer_size(window, &width, &height);
    zwlr_layer_surface_v1_ack_configure(surface, serial);
    if ((int)width != window->wl.width || (int)height != window->wl.height) {
        debug("Layer shell size changed to %ux%u in layer_surface_handle_configure\n", width, height);
        _glfwInputWindowSize(window, width, height);
        window->wl.width = width;
        window->wl.height = height;
        resizeFramebuffer(window);
        _glfwInputWindowDamage(window);
        layer_set_properties(window, false, window->wl.width, window->wl.height);
        if (window->wl.wp_viewport) wp_viewport_set_destination(window->wl.wp_viewport, window->wl.width, window->wl.height);
    }
    commit_window_surface_if_safe(window);
    if (!window->wl.window_fully_created) {
        if (!attach_temp_buffer_during_window_creation(window)) window->wl.window_fully_created = true;
    }
}

static void
layer_surface_handle_close_requested(void *data, struct zwlr_layer_surface_v1 *surface UNUSED) {
    _GLFWwindow *window = data;
    window->wl.window_fully_created = true;
    _glfwInputWindowCloseRequest(window);
}

static const struct zwlr_layer_surface_v1_listener zwlr_layer_surface_v1_listener = {
    .configure = layer_surface_handle_configure,
    .closed = layer_surface_handle_close_requested,
};

static bool
create_layer_shell_surface(_GLFWwindow *window) {
    if (!_glfw.wl.zwlr_layer_shell_v1) {
        _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland: wlr-layer-shell protocol unsupported by compositor");
        return false;
    }
    window->decorated = false; // shell windows must not have decorations
    struct wl_output *wl_output = find_output_by_name(window->wl.layer_shell.config.output_name);
#define ls window->wl.layer_shell.zwlr_layer_surface_v1
    ls = zwlr_layer_shell_v1_get_layer_surface(
        _glfw.wl.zwlr_layer_shell_v1, window->wl.surface, wl_output, get_layer_shell_layer(window), window->wl.appId[0] ? window->wl.appId : "kitty");
    if (!ls) {
        _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland: layer-surface creation failed");
        return false;
    }
    zwlr_layer_surface_v1_add_listener(ls, &zwlr_layer_surface_v1_listener, window);
    layer_set_properties(window, true, window->wl.width, window->wl.height);
    if (window->wl.wp_viewport) wp_viewport_set_destination(window->wl.wp_viewport, window->wl.width, window->wl.height);
    commit_window_surface(window);
    wl_display_roundtrip(_glfw.wl.display);
    window->wl.created = true;
#undef ls
    return true;
}

static void
set_toplevel_properties(_GLFWwindow *window) {
    // These are reset by the compositor whenever the toplevel is unmapped, so
    // they must be re-sent before every map, not just the first one.
    if (window->wl.appId[0]) xdg_toplevel_set_app_id(window->wl.xdg.toplevel, window->wl.appId);
    if (window->wl.windowTag[0] && _glfw.wl.xdg_toplevel_tag_manager_v1)
        xdg_toplevel_tag_manager_v1_set_toplevel_tag(_glfw.wl.xdg_toplevel_tag_manager_v1, window->wl.xdg.toplevel, window->wl.windowTag);

    if (window->wl.title) xdg_toplevel_set_title(window->wl.xdg.toplevel, window->wl.title);

    if (window->minwidth != GLFW_DONT_CARE && window->minheight != GLFW_DONT_CARE)
        xdg_toplevel_set_min_size(window->wl.xdg.toplevel, window->minwidth, window->minheight);
    if (window->maxwidth != GLFW_DONT_CARE && window->maxheight != GLFW_DONT_CARE)
        xdg_toplevel_set_max_size(window->wl.xdg.toplevel, window->maxwidth, window->maxheight);
}

static bool
create_window_desktop_surface(_GLFWwindow *window) {
    if (is_layer_shell(window)) return create_layer_shell_surface(window);

    window->wl.xdg.surface = xdg_wm_base_get_xdg_surface(_glfw.wl.wmBase, window->wl.surface);
    if (!window->wl.xdg.surface) {
        _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland: xdg-surface creation failed");
        return false;
    }

    xdg_surface_add_listener(window->wl.xdg.surface, &xdgSurfaceListener, window);

    window->wl.xdg.toplevel = xdg_surface_get_toplevel(window->wl.xdg.surface);
    if (!window->wl.xdg.toplevel) {
        _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland: xdg-toplevel creation failed");
        return false;
    }

#ifdef XDG_TOPLEVEL_WM_CAPABILITIES_SINCE_VERSION
    if (_glfw.wl.xdg_wm_base_version < XDG_TOPLEVEL_WM_CAPABILITIES_SINCE_VERSION) {
        window->wl.wm_capabilities.maximize = true;
        window->wl.wm_capabilities.minimize = true;
        window->wl.wm_capabilities.fullscreen = true;
        window->wl.wm_capabilities.window_menu = true;
    }
#endif
    xdg_toplevel_add_listener(window->wl.xdg.toplevel, &xdgToplevelListener, window);
    if (_glfw.wl.decorationManager) {
        window->wl.xdg.decoration = zxdg_decoration_manager_v1_get_toplevel_decoration(_glfw.wl.decorationManager, window->wl.xdg.toplevel);
        zxdg_toplevel_decoration_v1_add_listener(window->wl.xdg.decoration, &xdgDecorationListener, window);
    }

    set_toplevel_properties(window);

    if (window->monitor) {
        if (window->wl.wm_capabilities.fullscreen) xdg_toplevel_set_fullscreen(window->wl.xdg.toplevel, window->monitor->wl.output);
        else _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland compositor does not support fullscreen");
    } else {
        if (window->wl.maximize_on_first_show) {
            window->wl.maximize_on_first_show = false;
            xdg_toplevel_set_maximized(window->wl.xdg.toplevel);
        }
        setXdgDecorations(window);
    }

    commit_window_surface(window);
    wl_display_roundtrip(_glfw.wl.display);
    window->wl.created = true;

    return true;
}

static void
incrementCursorImage(_GLFWwindow *window) {
    if (window && window->wl.decorations.focus == CENTRAL_WINDOW && window->cursorMode != GLFW_CURSOR_HIDDEN) {
        _GLFWcursor *cursor = window->wl.currentCursor;
        if (cursor && cursor->wl.cursor && cursor->wl.cursor->image_count) {
            cursor->wl.currentImage += 1;
            cursor->wl.currentImage %= cursor->wl.cursor->image_count;
            setCursorImage(window, false);
            toggleTimer(&_glfw.wl.eventLoopData, _glfw.wl.cursorAnimationTimer, cursor->wl.cursor->image_count > 1);
            return;
        }
    }
    toggleTimer(&_glfw.wl.eventLoopData, _glfw.wl.cursorAnimationTimer, 1);
}

void
animateCursorImage(id_type timer_id UNUSED, void *data UNUSED) {
    incrementCursorImage(_glfw.wl.pointerFocus);
}

static void
abortOnFatalError(int last_error) {
    static bool abort_called = false;
    if (!abort_called) {
        abort_called = true;
        _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland: fatal display error: %s", strerror(last_error));
        if (_glfw.callbacks.application_close) _glfw.callbacks.application_close(GLFW_APPLICATION_CLOSE_FATAL_ERROR);
        else {
            _GLFWwindow *window = _glfw.windowListHead;
            while (window) {
                _glfwInputWindowCloseRequest(window);
                window = window->next;
            }
        }
    }
    // ensure the tick callback is called
    _glfw.wl.eventLoopData.wakeup_data_read = true;
}

static void
wayland_read_events(int poll_result, int events, void *data UNUSED) {
    EVDBG("wayland_read_events poll_result: %d events: %d", poll_result, events);
    if (poll_result > 0 && events) wl_display_read_events(_glfw.wl.display);
    else wl_display_cancel_read(_glfw.wl.display);
}

static void
handle_key_repeat_events(void) {
    uint64_t num_events = 0;
#ifdef HAS_TIMER_FD
    if (read(_glfw.wl.eventLoopData.key_repeat_fd, &num_events, sizeof(num_events)) < (ssize_t)sizeof(num_events)) return;
#else
    char buf[16];
    while (1) {
        ssize_t num = read(_glfw.wl.eventLoopData.key_repeat_fds[0], buf, sizeof(buf));
        if (num > 0) num_events += num;
        else if (num == 0 || errno != EINTR) break;
    }
#endif
    if (_glfw.wl.keyRepeatInfo.keyboardFocusId != _glfw.wl.keyboardFocusId || _glfw.wl.keyboardRepeatRate == 0) return;
    _GLFWwindow *window = _glfwWindowForId(_glfw.wl.keyboardFocusId);
    if (!window || !_glfw.wl.keyRepeatInfo.key) return;
    while (num_events--) glfw_xkb_handle_key_event(window, &_glfw.wl.xkb, _glfw.wl.keyRepeatInfo.key, GLFW_REPEAT, 0);
}

static void
handleEvents(monotonic_t timeout) {
    struct wl_display *display = _glfw.wl.display;
    errno = 0;
    EVDBG("starting handleEvents(%.2f)", monotonic_t_to_s_double(timeout));

    while (wl_display_prepare_read(display) != 0) {
        if (wl_display_dispatch_pending(display) == -1) {
            abortOnFatalError(errno);
            return;
        }
    }

    // If an error different from EAGAIN happens, we have likely been
    // disconnected from the Wayland session, try to handle that the best we
    // can.
    errno = 0;
    if (wl_display_flush(display) < 0 && errno != EAGAIN) {
        wl_display_cancel_read(display);
        abortOnFatalError(errno);
        return;
    }

    // we pass in wayland_read_events to ensure that the above wl_display_prepare_read call
    // is followed by either wl_display_cancel_read or wl_display_read_events
    // before any events/timers are dispatched. This allows other wayland functions
    // to be called in the event/timer handlers without causing a deadlock
    bool display_read_ok = pollForEvents(&_glfw.wl.eventLoopData, timeout, wayland_read_events);
    EVDBG("display_read_ok: %d", display_read_ok);
    if (display_read_ok) {
        int num = wl_display_dispatch_pending(display);
        (void)num;
        EVDBG("dispatched %d Wayland events", num);
    }
    glfw_ibus_dispatch(&_glfw.wl.xkb.ibus);
    glfw_dbus_session_bus_dispatch();
    EVDBG("other dispatch done");
    if (_glfw.wl.eventLoopData.wakeup_fd_ready) check_for_wakeup_events(&_glfw.wl.eventLoopData);
    if (_glfw.wl.eventLoopData.key_repeat_fd_ready) handle_key_repeat_events();
}

static struct wl_cursor *
try_cursor_names(struct wl_cursor_theme *theme, int arg_count, ...) {
    struct wl_cursor *ans = NULL;
    va_list ap;
    va_start(ap, arg_count);
    for (int i = 0; i < arg_count && !ans; i++) {
        const char *name = va_arg(ap, const char *);
        ans = wl_cursor_theme_get_cursor(theme, name);
    }
    va_end(ap);
    return ans;
}

struct wl_cursor *
_glfwLoadCursor(GLFWCursorShape shape, struct wl_cursor_theme *theme) {
    static bool warnings[GLFW_INVALID_CURSOR] = {0};
    if (!theme) return NULL;
#define NUMARGS(...) (sizeof((const char *[]){__VA_ARGS__}) / sizeof(const char *))
#define C(name, ...)                                                                                    \
    case name: {                                                                                        \
        ans = try_cursor_names(theme, NUMARGS(__VA_ARGS__), __VA_ARGS__);                               \
        if (!ans && !warnings[name]) {                                                                  \
            _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland: Could not find standard cursor: %s", #name); \
            warnings[name] = true;                                                                      \
        }                                                                                               \
        break;                                                                                          \
    }

    struct wl_cursor *ans = NULL;
    switch (shape) {
        /* start glfw to xc mapping (auto generated by gen-key-constants.py do not edit) */
        C(GLFW_DEFAULT_CURSOR, "default", "left_ptr");
        C(GLFW_TEXT_CURSOR, "text", "xterm", "ibeam");
        C(GLFW_POINTER_CURSOR, "pointing_hand", "pointer", "hand2", "hand");
        C(GLFW_HELP_CURSOR, "help", "question_arrow", "whats_this");
        C(GLFW_WAIT_CURSOR, "wait", "clock", "watch");
        C(GLFW_PROGRESS_CURSOR, "progress", "half-busy", "left_ptr_watch");
        C(GLFW_CROSSHAIR_CURSOR, "crosshair", "tcross");
        C(GLFW_CELL_CURSOR, "cell", "plus", "cross");
        C(GLFW_VERTICAL_TEXT_CURSOR, "vertical-text");
        C(GLFW_MOVE_CURSOR, "move", "fleur", "pointer-move");
        C(GLFW_E_RESIZE_CURSOR, "e-resize", "right_side");
        C(GLFW_NE_RESIZE_CURSOR, "ne-resize", "top_right_corner");
        C(GLFW_NW_RESIZE_CURSOR, "nw-resize", "top_left_corner");
        C(GLFW_N_RESIZE_CURSOR, "n-resize", "top_side");
        C(GLFW_SE_RESIZE_CURSOR, "se-resize", "bottom_right_corner");
        C(GLFW_SW_RESIZE_CURSOR, "sw-resize", "bottom_left_corner");
        C(GLFW_S_RESIZE_CURSOR, "s-resize", "bottom_side");
        C(GLFW_W_RESIZE_CURSOR, "w-resize", "left_side");
        C(GLFW_EW_RESIZE_CURSOR, "ew-resize", "sb_h_double_arrow", "split_h");
        C(GLFW_NS_RESIZE_CURSOR, "ns-resize", "sb_v_double_arrow", "split_v");
        C(GLFW_NESW_RESIZE_CURSOR, "nesw-resize", "size_bdiag", "size-bdiag");
        C(GLFW_NWSE_RESIZE_CURSOR, "nwse-resize", "size_fdiag", "size-fdiag");
        C(GLFW_ZOOM_IN_CURSOR, "zoom-in", "zoom_in");
        C(GLFW_ZOOM_OUT_CURSOR, "zoom-out", "zoom_out");
        C(GLFW_ALIAS_CURSOR, "dnd-link");
        C(GLFW_COPY_CURSOR, "dnd-copy");
        C(GLFW_NOT_ALLOWED_CURSOR, "not-allowed", "forbidden", "crossed_circle");
        C(GLFW_NO_DROP_CURSOR, "no-drop", "dnd-no-drop");
        C(GLFW_GRAB_CURSOR, "grab", "openhand", "hand1");
        C(GLFW_GRABBING_CURSOR, "grabbing", "closedhand", "dnd-none");
            /* end glfw to xc mapping */
        case GLFW_INVALID_CURSOR: break;
    }
    return ans;
#undef NUMARGS
#undef C
}

//////////////////////////////////////////////////////////////////////////
//////                       GLFW platform API                      //////
//////////////////////////////////////////////////////////////////////////

int
_glfwPlatformCreateWindow(_GLFWwindow *window, const _GLFWwndconfig *wndconfig, const _GLFWfbconfig *fbconfig, const GLFWLayerShellConfig *lsc) {
    window->wl.layer_shell.config = lsc ? *lsc : (GLFWLayerShellConfig){0};
    // Compositors without xdg-decoration such as mutter need client side
    // decorations, whose titlebar height depends on desktop settings. Wait
    // briefly for them, to avoid resizing the window right after it is mapped.
    if (!_glfw.wl.decorationManager && wndconfig->decorated && !is_layer_shell(window)) glfw_wait_for_desktop_settings(ms_to_monotonic_t(200ll));
    csd_initialize_metrics(window);
    window->wl.transparent = fbconfig->transparent;
    strncpy(window->wl.appId, wndconfig->wl.appId, sizeof(window->wl.appId));
    strncpy(window->wl.windowTag, wndconfig->wl.windowTag, sizeof(window->wl.windowTag));
    window->swaps_disallowed = true;

    if (!create_surface(window, wndconfig)) return false;
    if (wndconfig->title) window->wl.title = _glfw_strdup(wndconfig->title);
    if (wndconfig->maximized) window->wl.maximize_on_first_show = true;
    if (wndconfig->visible) {
        if (!create_window_desktop_surface(window)) return false;
        window->wl.visible = true;
    } else {
        window->wl.visible = false;
        window->wl.xdg.surface = NULL;
        window->wl.xdg.toplevel = NULL;
        window->wl.layer_shell.zwlr_layer_surface_v1 = NULL;
    }


    window->wl.currentCursor = NULL;
    // Don't set window->wl.cursorTheme to NULL here.

    window->wl.monitors = calloc(1, sizeof(_GLFWmonitor *));
    window->wl.monitorsCount = 0;
    window->wl.monitorsSize = 1;
    // looping till window fully created attaches a single pixel buffer to the window,
    // this cannot be done once the GPU driver starts rendering to the window, which it
    // does only after the window is created.
    if (window->wl.visible) loop_till_window_fully_created(window);
    return true;
}

void
_glfwPlatformDestroyWindow(_GLFWwindow *window) {
    if (window == _glfw.wl.pointerFocus) {
        _glfw.wl.pointerFocus = NULL;
        _glfwInputCursorEnter(window, false);
    }
    if (window->id == _glfw.wl.keyboardFocusId) {
        _glfw.wl.keyboardFocusId = 0;
        _glfwInputWindowFocus(window, false);
    }
    if (window->id == _glfw.wl.keyRepeatInfo.keyboardFocusId) { _glfw.wl.keyRepeatInfo.keyboardFocusId = 0; }
    if (window->wl.keyboard_shortcuts_inhibitor) zwp_keyboard_shortcuts_inhibitor_v1_destroy(window->wl.keyboard_shortcuts_inhibitor);

    if (window->wl.temp_buffer_used_during_window_creation) wl_buffer_destroy(window->wl.temp_buffer_used_during_window_creation);

    if (window->wl.wp_fractional_scale_v1) wp_fractional_scale_v1_destroy(window->wl.wp_fractional_scale_v1);
    if (window->wl.wp_viewport) wp_viewport_destroy(window->wl.wp_viewport);
    if (window->wl.org_kde_kwin_blur) org_kde_kwin_blur_release(window->wl.org_kde_kwin_blur);
    if (window->wl.ext_background_effect_surface_v1) ext_background_effect_surface_v1_destroy(window->wl.ext_background_effect_surface_v1);

    csd_free_all_resources(window);
    if (window->wl.xdg.decoration) zxdg_toplevel_decoration_v1_destroy(window->wl.xdg.decoration);

    if (window->wl.xdg.toplevel) xdg_toplevel_destroy(window->wl.xdg.toplevel);

    if (window->wl.xdg.surface) xdg_surface_destroy(window->wl.xdg.surface);

    if (window->wl.layer_shell.zwlr_layer_surface_v1) zwlr_layer_surface_v1_destroy(window->wl.layer_shell.zwlr_layer_surface_v1);

    if (window->wl.surface) wl_surface_destroy(window->wl.surface);

    free(window->wl.title);
    free(window->wl.monitors);
    if (window->wl.frameCallbackData.current_wl_callback) wl_callback_destroy(window->wl.frameCallbackData.current_wl_callback);
}

void
_glfwPlatformSetWindowTitle(_GLFWwindow *window, const char *title) {
    if (window->wl.title) {
        if (title && strcmp(title, window->wl.title) == 0) return;
        free(window->wl.title);
    } else if (!title) return;
    // Wayland cannot handle requests larger than ~8200 bytes. Sending
    // one causes an abort(). Since titles this large are meaningless anyway
    // ensure they do not happen.
    window->wl.title = utf_8_strndup(title, 2048);
    if (window->wl.xdg.toplevel) {
        xdg_toplevel_set_title(window->wl.xdg.toplevel, window->wl.title);
        csd_change_title(window);
        commit_window_surface_if_safe(window);
    }
}

void
_glfwPlatformSetWindowIcon(_GLFWwindow *window, int count, const GLFWimage *images) {
    if (is_layer_shell(window)) {
        _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland: Cannot set window icon on layer shell surfaces");
        return;
    }
    if (!window->wl.xdg.toplevel) {
        _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland: Ignoring attempt to set window icon on window without a toplevel");
        return;
    }
    if (!_glfw.wl.xdg_toplevel_icon_manager_v1) {
        static bool warned_once = false;
        if (!warned_once) {
            _glfwInputError(GLFW_FEATURE_UNAVAILABLE, "Wayland: The compositor does not support changing window icons");
            warned_once = true;
        }
        return;
    }
    if (!count) {
        xdg_toplevel_icon_manager_v1_set_icon(_glfw.wl.xdg_toplevel_icon_manager_v1, window->wl.xdg.toplevel, NULL);
        return;
    }
    struct wl_buffer **buffers = malloc(sizeof(struct wl_buffer *) * count);
    if (!buffers) return;
    size_t total_data_size = 0;
    for (int i = 0; i < count; i++) total_data_size += (size_t)images[i].width * images[i].height * 4;
    int fd = createAnonymousFile(total_data_size);
    if (fd < 0) {
        _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland: Creating a buffer file for %ld B failed: %s", (long)total_data_size, strerror(errno));
        free(buffers);
        return;
    }
    unsigned char *data = mmap(NULL, total_data_size, PROT_READ | PROT_WRITE, MAP_SHARED, fd, 0);
    if (data == MAP_FAILED) {
        _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland: mmap failed: %s", strerror(errno));
        free(buffers);
        close(fd);
        return;
    }
    struct wl_shm_pool *pool = wl_shm_create_pool(_glfw.wl.shm, fd, total_data_size);
    struct xdg_toplevel_icon_v1 *icon = xdg_toplevel_icon_manager_v1_create_icon(_glfw.wl.xdg_toplevel_icon_manager_v1);
    size_t pos = 0;
    for (int i = 0; i < count; i++) {
        const size_t sz = (size_t)images[i].width * images[i].height * 4;
        convert_glfw_image_to_wayland_image(images + i, data + pos);
        buffers[i] = wl_shm_pool_create_buffer(pool, pos, images[i].width, images[i].height, images[i].width * 4, WL_SHM_FORMAT_ARGB8888);
        xdg_toplevel_icon_v1_add_buffer(icon, buffers[i], 1);
        pos += sz;
    }
    xdg_toplevel_icon_manager_v1_set_icon(_glfw.wl.xdg_toplevel_icon_manager_v1, window->wl.xdg.toplevel, icon);
    xdg_toplevel_icon_v1_destroy(icon);
    for (int i = 0; i < count; i++) wl_buffer_destroy(buffers[i]);
    free(buffers);
    wl_shm_pool_destroy(pool);
    munmap(data, total_data_size);
    close(fd);
}

void
_glfwPlatformGetWindowPos(_GLFWwindow *window UNUSED, int *xpos UNUSED, int *ypos UNUSED) {
    // A Wayland client is not aware of its position, so just warn and leave it
    // as (0, 0)
    static bool warned_once = false;
    if (!warned_once) {
        _glfwInputError(GLFW_FEATURE_UNAVAILABLE, "Wayland: The platform does not provide the window position");
        warned_once = true;
    }
}

void
_glfwPlatformSetWindowPos(_GLFWwindow *window UNUSED, int xpos UNUSED, int ypos UNUSED) {
    // A Wayland client can not set its position, so just warn

    _glfwInputError(GLFW_FEATURE_UNAVAILABLE, "Wayland: The platform does not support setting the window position");
}

void
_glfwPlatformGetWindowSize(_GLFWwindow *window, int *width, int *height) {
    if (width) *width = window->wl.width;
    if (height) *height = window->wl.height;
}

void
_glfwPlatformSetWindowSize(_GLFWwindow *window, int width, int height) {
    if (is_layer_shell(window)) {
        _glfwInputError(GLFW_FEATURE_UNAVAILABLE, "Wayland: Resizing of layer shell surfaces is not supported");
        return;
    }
    if (width != window->wl.width || height != window->wl.height) {
        if (window->wl.current.toplevel_states & TOPLEVEL_STATE_DOCKED) {
            _glfwInputError(GLFW_FEATURE_UNAVAILABLE, "Wayland: Resizing of docked windows is not supported");
            return;
        }
        window->wl.user_requested_content_size.width = width;
        window->wl.user_requested_content_size.height = height;
        int32_t w = 0, h = 0;
        csd_set_window_geometry(window, &w, &h);
        window->wl.width = w;
        window->wl.height = h;
        resizeFramebuffer(window);
        csd_set_visible(window, csd_should_window_be_decorated(window)); // resizes the csd iff the window currently has csd
        commit_window_surface_if_safe(window);
        inform_compositor_of_window_geometry(window, "SetWindowSize");
    }
}

void
_glfwPlatformSetWindowSizeLimits(_GLFWwindow *window, int minwidth, int minheight, int maxwidth, int maxheight) {
    if (window->wl.xdg.toplevel) {
        if (minwidth == GLFW_DONT_CARE || minheight == GLFW_DONT_CARE) minwidth = minheight = 0;
        if (maxwidth == GLFW_DONT_CARE || maxheight == GLFW_DONT_CARE) maxwidth = maxheight = 0;
        xdg_toplevel_set_min_size(window->wl.xdg.toplevel, minwidth, minheight);
        xdg_toplevel_set_max_size(window->wl.xdg.toplevel, maxwidth, maxheight);
        commit_window_surface_if_safe(window);
    }
}

void
_glfwPlatformSetWindowAspectRatio(_GLFWwindow *window UNUSED, int numer UNUSED, int denom UNUSED) {
    // TODO: find out how to trigger a resize.
    // The actual limits are checked in the xdg_toplevel::configure handler.
    _glfwInputError(GLFW_FEATURE_UNIMPLEMENTED, "Wayland: Window aspect ratio not yet implemented");
}

void
_glfwPlatformSetWindowSizeIncrements(_GLFWwindow *window UNUSED, int widthincr UNUSED, int heightincr UNUSED) {
    // TODO: find out how to trigger a resize.
    // The actual limits are checked in the xdg_toplevel::configure handler.
}

void
_glfwPlatformGetFramebufferSize(_GLFWwindow *window, int *width, int *height) {
    _glfwPlatformGetWindowSize(window, width, height);
    double fscale = _glfwWaylandWindowScale(window);
    if (width) *width = (int)round(*width * fscale);
    if (height) *height = (int)round(*height * fscale);
}

void
_glfwPlatformGetWindowFrameSize(_GLFWwindow *window, int *left, int *top, int *right, int *bottom) {
    if (window->decorated && !window->monitor && !window->wl.decorations.serverSide) {
        if (top)
            *top = window->wl.decorations.titlebar_hidden ? 0 : window->wl.decorations.metrics.top - window->wl.decorations.metrics.visible_titlebar_height;
        if (left) *left = window->wl.decorations.metrics.width;
        if (right) *right = window->wl.decorations.metrics.width;
        if (bottom) *bottom = window->wl.decorations.metrics.width;
    }
}

void
_glfwPlatformGetWindowContentScale(_GLFWwindow *window, float *xscale, float *yscale) {
    float fscale = (float)_glfwWaylandWindowScale(window);
    if (xscale) *xscale = fscale;
    if (yscale) *yscale = fscale;
}

monotonic_t
_glfwPlatformGetDoubleClickInterval(_GLFWwindow *window UNUSED) {
    return ms_to_monotonic_t(500ll);
}

void
_glfwPlatformGetKeyboardRepeatDelay(monotonic_t *delay, monotonic_t *interval) {
    if (delay) *delay = _glfw.wl.keyboardRepeatDelay;
    if (interval && _glfw.wl.keyboardRepeatRate > 0) *interval = s_to_monotonic_t(1ll) / (monotonic_t)_glfw.wl.keyboardRepeatRate;
}

void
_glfwPlatformIconifyWindow(_GLFWwindow *window) {
    if (window->wl.xdg.toplevel) {
        if (window->wl.wm_capabilities.minimize) xdg_toplevel_set_minimized(window->wl.xdg.toplevel);
        else _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland compositor does not support minimizing windows");
    }
}

void
_glfwPlatformRestoreWindow(_GLFWwindow *window) {
    if (window->wl.xdg.toplevel) {
        if (window->monitor) xdg_toplevel_unset_fullscreen(window->wl.xdg.toplevel);
        if (window->wl.current.toplevel_states & TOPLEVEL_STATE_MAXIMIZED) xdg_toplevel_unset_maximized(window->wl.xdg.toplevel);
        // There is no way to unset minimized, or even to know if we are
        // minimized, so there is nothing to do in this case.
    }
    _glfwInputWindowMonitor(window, NULL);
}

void
_glfwPlatformMaximizeWindow(_GLFWwindow *window) {
    if (window->wl.xdg.toplevel) {
        if (window->wl.wm_capabilities.maximize) xdg_toplevel_set_maximized(window->wl.xdg.toplevel);
        else _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland compositor does not support maximizing windows");
    }
}

void
_glfwPlatformShowWindow(_GLFWwindow *window, bool move_to_active_screen UNUSED) {
    if (!window->wl.visible) {
        if (!window->wl.created) {
            create_window_desktop_surface(window);
            window->wl.visible = true;
        } else {
            // workaround for kwin layer shell bug: https://bugs.kde.org/show_bug.cgi?id=503121
            if (is_layer_shell(window)) layer_set_properties(window, false, window->wl.width, window->wl.height);
            else if (window->wl.xdg.toplevel) {
                // Unmapping an xdg_toplevel resets all its state, so restore it
                set_toplevel_properties(window);
                const WaylandWindowState states = window->wl.current.toplevel_states;
                if (states & TOPLEVEL_STATE_FULLSCREEN) setFullscreen(window, NULL, true);
                else if ((states & TOPLEVEL_STATE_MAXIMIZED) && window->wl.wm_capabilities.maximize) xdg_toplevel_set_maximized(window->wl.xdg.toplevel);
                setXdgDecorations(window);
            }
            window->wl.visible = true;
            commit_window_surface(window);
        }
        debug("Window %llu mapped waiting for configure event from compositor\n", window->id);
    }
}

void
_glfwPlatformHideWindow(_GLFWwindow *window) {
    if (!window->wl.visible) return;
    wl_surface_attach(window->wl.surface, NULL, 0, 0);
    window->wl.once.surface_configured = false;
    window->swaps_disallowed = true;
    window->wl.visible = false;
    commit_window_surface(window);
    debug("Window %llu unmapped\n", window->id);
    // Some compositors, such as sway, do not send a keyboard leave event when
    // a layer shell surface is unmapped, and a hidden window cannot have
    // keyboard focus. The compositor sends the leave event when the window is
    // shown again, which is then ignored, as the window no longer has focus.
    _glfwWaylandDropKeyboardFocus(window);
}

bool
_glfwPlatformSetLayerShellConfig(_GLFWwindow *window, const GLFWLayerShellConfig *value) {
    if (!is_layer_shell(window)) return false;
    if (value) window->wl.layer_shell.config = *value;
    uint32_t width, height;
    calculate_layer_size(window, &width, &height);
    layer_set_properties(window, false, width, height);
    commit_window_surface(window);
    return true;
}

static void
request_attention(GLFWwindow *window, const char *token, void *data UNUSED) {
    if (window && token && token[0] && _glfw.wl.xdg_activation_v1)
        xdg_activation_v1_activate(_glfw.wl.xdg_activation_v1, token, ((_GLFWwindow *)window)->wl.surface);
}

static bool
has_activation_in_flight(_GLFWwindow *window, GLFWactivationcallback callback) {
    for (size_t i = 0; i < _glfw.wl.activation_requests.sz; i++) {
        glfw_wl_xdg_activation_request *r = _glfw.wl.activation_requests.array + i;
        if (r->window_id == window->id && r->callback == callback) return true;
    }
    return false;
}

void
_glfwPlatformSetWindowAttention(_GLFWwindow *window, bool requested) {
    // Activation requests cannot be withdrawn once made
    if (requested && !has_activation_in_flight(window, request_attention)) get_activation_token(window, 0, request_attention, NULL);
}

int
_glfwPlatformWindowBell(_GLFWwindow *window UNUSED) {
    // TODO: Use an actual Wayland API to implement this when one becomes available
    return false;
}

static void
focus_window(GLFWwindow *window, const char *token, void *data UNUSED) {
    if (!window) return;
    if (token && token[0] && _glfw.wl.xdg_activation_v1) xdg_activation_v1_activate(_glfw.wl.xdg_activation_v1, token, ((_GLFWwindow *)window)->wl.surface);
    else {
        _glfwInputError(
            GLFW_PLATFORM_ERROR,
            "Wayland: Window focus request via xdg-activation protocol was denied or is unsupported by the compositor. Use a better compositor.");
    }
}

void
_glfwPlatformFocusWindow(_GLFWwindow *window UNUSED) {
    // Attempt to focus the window by using the activation protocol, whether it works
    // is entirely compositor dependent and as we all know Wayland and its ecosystem is
    // the product of morons.
    if (_glfw.wl.input_serial && !has_activation_in_flight(window, focus_window)) get_activation_token(window, _glfw.wl.input_serial, focus_window, NULL);
}

void
_glfwPlatformSetWindowMonitor(
    _GLFWwindow *window, _GLFWmonitor *monitor, int xpos UNUSED, int ypos UNUSED, int width UNUSED, int height UNUSED, int refreshRate UNUSED) {
    setFullscreen(window, monitor, monitor != NULL);
    _glfwInputWindowMonitor(window, monitor);
}

int
_glfwPlatformWindowFocused(_GLFWwindow *window) {
    return _glfw.wl.keyboardFocusId == (window ? window->id : 0);
}

int
_glfwPlatformWindowOccluded(_GLFWwindow *window UNUSED) {
#ifdef XDG_TOPLEVEL_STATE_SUSPENDED_SINCE_VERSION
    return (window->wl.current.toplevel_states & TOPLEVEL_STATE_SUSPENDED) != 0;
#endif
    return false;
}

int
_glfwPlatformWindowIconified(_GLFWwindow *window UNUSED) {
    // xdg-shell doesn’t give any way to request whether a surface is
    // iconified.
    return false;
}

int
_glfwPlatformWindowVisible(_GLFWwindow *window) {
    return window->wl.visible;
}

int
_glfwPlatformWindowMaximized(_GLFWwindow *window) {
    return window->wl.current.toplevel_states & TOPLEVEL_STATE_MAXIMIZED;
}

int
_glfwPlatformWindowHovered(_GLFWwindow *window) {
    return window->wl.hovered;
}

int
_glfwPlatformFramebufferTransparent(_GLFWwindow *window) {
    return window->wl.transparent;
}

void
_glfwPlatformSetWindowResizable(_GLFWwindow *window UNUSED, bool enabled UNUSED) {
    // TODO
    _glfwInputError(GLFW_FEATURE_UNIMPLEMENTED, "Wayland: Window attribute setting not implemented yet");
}

void
_glfwPlatformSetWindowFloating(_GLFWwindow *window UNUSED, bool enabled UNUSED) {
    // TODO
    _glfwInputError(GLFW_FEATURE_UNIMPLEMENTED, "Wayland: Window attribute setting not implemented yet");
}

void
_glfwPlatformSetWindowMousePassthrough(_GLFWwindow *window, bool enabled) {
    if (enabled) {
        struct wl_region *region = wl_compositor_create_region(_glfw.wl.compositor);
        wl_surface_set_input_region(window->wl.surface, region);
        wl_region_destroy(region);
    } else wl_surface_set_input_region(window->wl.surface, 0);
    commit_window_surface_if_safe(window);
}

float
_glfwPlatformGetWindowOpacity(_GLFWwindow *window UNUSED) {
    return 1.f;
}

void
_glfwPlatformSetWindowOpacity(_GLFWwindow *window UNUSED, float opacity UNUSED) {
    _glfwInputError(GLFW_FEATURE_UNAVAILABLE, "Wayland: The platform does not support setting the window opacity");
}

void
_glfwPlatformSetRawMouseMotion(_GLFWwindow *window UNUSED, bool enabled UNUSED) {
    // This is handled in relativePointerHandleRelativeMotion
}

bool
_glfwPlatformRawMouseMotionSupported(void) {
    return true;
}

void
_glfwPlatformPollEvents(void) {
    wl_display_dispatch_pending(_glfw.wl.display);
    handleEvents(0);
}

void
_glfwPlatformWaitEvents(void) {
    monotonic_t timeout = wl_display_dispatch_pending(_glfw.wl.display) > 0 ? 0 : -1;
    handleEvents(timeout);
}

void
_glfwPlatformWaitEventsTimeout(monotonic_t timeout) {
    if (wl_display_dispatch_pending(_glfw.wl.display) > 0) timeout = 0;
    handleEvents(timeout);
}

void
_glfwPlatformPostEmptyEvent(void) {
    wakeupEventLoop(&_glfw.wl.eventLoopData);
}

void
_glfwPlatformGetCursorPos(_GLFWwindow *window, double *xpos, double *ypos) {
    if (xpos) *xpos = window->wl.cursorPosX;
    if (ypos) *ypos = window->wl.cursorPosY;
}

static bool isPointerLocked(_GLFWwindow *window);

void
_glfwPlatformSetCursorPos(_GLFWwindow *window, double x, double y) {
    if (isPointerLocked(window)) {
        zwp_locked_pointer_v1_set_cursor_position_hint(window->wl.pointerLock.lockedPointer, wl_fixed_from_double(x), wl_fixed_from_double(y));
        commit_window_surface_if_safe(window);
    }
}

void
_glfwPlatformSetCursorMode(_GLFWwindow *window, int mode UNUSED) {
    _glfwPlatformSetCursor(window, window->wl.currentCursor);
}

const char *
_glfwPlatformGetNativeKeyName(int native_key) {
    return glfw_xkb_keysym_name(native_key);
}

int
_glfwPlatformGetNativeKeyForKey(uint32_t key) {
    return glfw_xkb_sym_for_key(key);
}

int
_glfwPlatformCreateCursor(_GLFWcursor *cursor, const GLFWimage *image, int xhot, int yhot, int count UNUSED) {
    cursor->wl.buffer = createShmBuffer(image, false, true);
    if (!cursor->wl.buffer) return false;

    cursor->wl.width = image->width;
    cursor->wl.height = image->height;
    cursor->wl.xhot = xhot;
    cursor->wl.yhot = yhot;
    cursor->wl.scale = -1;
    cursor->wl.shape = GLFW_INVALID_CURSOR;
    return true;
}

int
_glfwPlatformCreateStandardCursor(_GLFWcursor *cursor, GLFWCursorShape shape) {
    // Don't actually load the cursor at this point,
    // because there's not enough info to be properly HiDPI aware.
    cursor->wl.cursor = NULL;
    cursor->wl.currentImage = 0;
    cursor->wl.scale = 0;
    cursor->wl.shape = shape;
    return true;
}

void
_glfwPlatformDestroyCursor(_GLFWcursor *cursor) {
    // If it's a standard cursor we don't need to do anything here
    if (cursor->wl.cursor) return;

    if (cursor->wl.buffer) wl_buffer_destroy(cursor->wl.buffer);
}

static void
relativePointerHandleRelativeMotion(
    void *data,
    struct zwp_relative_pointer_v1 *pointer UNUSED,
    uint32_t timeHi,
    uint32_t timeLo,
    wl_fixed_t dx,
    wl_fixed_t dy,
    wl_fixed_t dxUnaccel,
    wl_fixed_t dyUnaccel) {
    _GLFWwindow *window = data;
    double xpos = window->virtualCursorPosX;
    double ypos = window->virtualCursorPosY;

    if (window->cursorMode != GLFW_CURSOR_DISABLED) return;

    if (window->rawMouseMotion) {
        xpos += wl_fixed_to_double(dxUnaccel);
        ypos += wl_fixed_to_double(dyUnaccel);
    } else {
        xpos += wl_fixed_to_double(dx);
        ypos += wl_fixed_to_double(dy);
    }

    // The time is in microseconds, on the same clock as wl_pointer event times
    const uint64_t time_us = ((uint64_t)timeHi << 32) | timeLo;
    _glfwInputCursorPos(window, xpos, ypos, time_us <= UINT64_MAX / 1000u ? event_time_ns_to_monotonic(time_us * 1000u) : 0);
}

static const struct zwp_relative_pointer_v1_listener relativePointerListener = {relativePointerHandleRelativeMotion};

static void
lockedPointerHandleLocked(void *data UNUSED, struct zwp_locked_pointer_v1 *lockedPointer UNUSED) {}

static void
unlockPointer(_GLFWwindow *window) {
    struct zwp_relative_pointer_v1 *relativePointer = window->wl.pointerLock.relativePointer;
    struct zwp_locked_pointer_v1 *lockedPointer = window->wl.pointerLock.lockedPointer;

    zwp_relative_pointer_v1_destroy(relativePointer);
    zwp_locked_pointer_v1_destroy(lockedPointer);

    window->wl.pointerLock.relativePointer = NULL;
    window->wl.pointerLock.lockedPointer = NULL;
}

static void lockPointer(_GLFWwindow *window UNUSED);

static void
lockedPointerHandleUnlocked(void *data UNUSED, struct zwp_locked_pointer_v1 *lockedPointer UNUSED) {}

static const struct zwp_locked_pointer_v1_listener lockedPointerListener = {lockedPointerHandleLocked, lockedPointerHandleUnlocked};

static void
lockPointer(_GLFWwindow *window) {
    struct zwp_relative_pointer_v1 *relativePointer;
    struct zwp_locked_pointer_v1 *lockedPointer;

    if (!_glfw.wl.relativePointerManager) {
        _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland: no relative pointer manager");
        return;
    }

    relativePointer = zwp_relative_pointer_manager_v1_get_relative_pointer(_glfw.wl.relativePointerManager, _glfw.wl.pointer);
    zwp_relative_pointer_v1_add_listener(relativePointer, &relativePointerListener, window);

    lockedPointer = zwp_pointer_constraints_v1_lock_pointer(
        _glfw.wl.pointerConstraints, window->wl.surface, _glfw.wl.pointer, NULL, ZWP_POINTER_CONSTRAINTS_V1_LIFETIME_PERSISTENT);
    zwp_locked_pointer_v1_add_listener(lockedPointer, &lockedPointerListener, window);

    window->wl.pointerLock.relativePointer = relativePointer;
    window->wl.pointerLock.lockedPointer = lockedPointer;

    set_cursor_surface(NULL, 0, 0, "lockPointer");
}

static bool
isPointerLocked(_GLFWwindow *window) {
    return window->wl.pointerLock.lockedPointer != NULL;
}

void
_glfwPlatformSetCursor(_GLFWwindow *window, _GLFWcursor *cursor) {
    if (!_glfw.wl.pointer) return;

    window->wl.currentCursor = cursor;

    // If we're not in the correct window just save the cursor
    // the next time the pointer enters the window the cursor will change
    if (window != _glfw.wl.pointerFocus || window->wl.decorations.focus != CENTRAL_WINDOW) return;

    // Unlock possible pointer lock if no longer disabled.
    if (window->cursorMode != GLFW_CURSOR_DISABLED && isPointerLocked(window)) unlockPointer(window);

    if (window->cursorMode == GLFW_CURSOR_NORMAL) {
        setCursorImage(window, false);
    } else if (window->cursorMode == GLFW_CURSOR_DISABLED) {
        if (!isPointerLocked(window)) lockPointer(window);
    } else if (window->cursorMode == GLFW_CURSOR_HIDDEN) {
        set_cursor_surface(NULL, 0, 0, "_glfwPlatformSetCursor");
    }
}

static bool
write_all(int fd, const char *data, size_t sz) {
    monotonic_t start = glfwGetTime();
    size_t pos = 0;
    while (pos < sz && glfwGetTime() - start < s_to_monotonic_t(2ll)) {
        ssize_t ret = write(fd, data + pos, sz - pos);
        if (ret < 0) {
            if (errno == EAGAIN || errno == EINTR) continue;
            _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland: Could not copy writing to destination fd failed with error: %s", strerror(errno));
            return false;
        }
        if (ret > 0) {
            start = glfwGetTime();
            pos += ret;
        }
    }
    return pos >= sz;
}

static void
send_clipboard_data(const _GLFWClipboardData *cd, const char *mime, int fd) {
    if (strcmp(mime, "text/plain;charset=utf-8") == 0 || strcmp(mime, "UTF8_STRING") == 0 || strcmp(mime, "TEXT") == 0 || strcmp(mime, "STRING") == 0)
        mime = "text/plain";
    GLFWDataChunk chunk = cd->get_data(mime, NULL, cd->ctype);
    void *iter = chunk.iter;
    if (!iter) return;
    bool keep_going = true;
    while (keep_going) {
        chunk = cd->get_data(mime, iter, cd->ctype);
        if (!chunk.sz) break;
        if (!write_all(fd, chunk.data, chunk.sz)) keep_going = false;
        if (chunk.free) chunk.free((void *)chunk.free_data);
    }
    cd->get_data(NULL, iter, cd->ctype);
}

static void
_glfwSendClipboardText(void *data UNUSED, struct wl_data_source *data_source UNUSED, const char *mime_type, int fd) {
    send_clipboard_data(&_glfw.clipboard, mime_type, fd);
    close(fd);
}

static void
_glfwSendPrimarySelectionText(void *data UNUSED, struct zwp_primary_selection_source_v1 *primary_selection_source UNUSED, const char *mime_type, int fd) {
    send_clipboard_data(&_glfw.primary, mime_type, fd);
    close(fd);
}

static void
read_offer(int data_pipe, GLFWclipboardwritedatafun write_data, void *object) {
    wl_display_flush(_glfw.wl.display);
    struct pollfd fds;
    fds.fd = data_pipe;
    fds.events = POLLIN;
    monotonic_t start = glfwGetTime();
#define bail(...)                                          \
    {                                                      \
        _glfwInputError(GLFW_PLATFORM_ERROR, __VA_ARGS__); \
        close(data_pipe);                                  \
        return;                                            \
    }

    char buf[8192];

    while (glfwGetTime() - start < s_to_monotonic_t(2ll)) {
        int ret = poll(&fds, 1, 2000);
        if (ret == -1) {
            if (errno == EINTR) continue;
            bail("Wayland: Failed to poll clipboard data from pipe with error: %s", strerror(errno));
        }
        if (!ret) { bail("Wayland: Failed to read clipboard data from pipe (timed out)"); }
        ret = read(data_pipe, buf, sizeof(buf));
        if (ret == -1) {
            if (errno == EINTR || errno == EAGAIN || errno == EWOULDBLOCK) continue;
            bail("Wayland: Failed to read clipboard data from pipe with error: %s", strerror(errno));
        }
        if (ret == 0) {
            close(data_pipe);
            return;
        }
        if (!write_data(object, buf, ret)) bail("Wayland: call to write_data() failed with data from data offer");
        start = glfwGetTime();
    }
    bail("Wayland: Failed to read clipboard data from pipe (timed out)");
#undef bail
}


static void
read_clipboard_data_offer(struct wl_data_offer *data_offer, const char *mime, GLFWclipboardwritedatafun write_data, void *object) {
    int pipefd[2];
    if (pipe2(pipefd, O_CLOEXEC) != 0) return;
    wl_data_offer_receive(data_offer, mime, pipefd[1]);
    close(pipefd[1]);
    read_offer(pipefd[0], write_data, object);
}

static void
read_primary_selection_offer(
    struct zwp_primary_selection_offer_v1 *primary_selection_offer, const char *mime, GLFWclipboardwritedatafun write_data, void *object) {
    int pipefd[2];
    if (pipe2(pipefd, O_CLOEXEC) != 0) return;
    zwp_primary_selection_offer_v1_receive(primary_selection_offer, mime, pipefd[1]);
    close(pipefd[1]);
    read_offer(pipefd[0], write_data, object);
}

static void
data_source_canceled(void *data UNUSED, struct wl_data_source *wl_data_source) {
    if (_glfw.wl.dataSourceForClipboard == wl_data_source) {
        _glfw.wl.dataSourceForClipboard = NULL;
        _glfw.wl.clipboard_copy_mime[0] = 0;
        _glfw_free_clipboard_data(&_glfw.clipboard);
        _glfwInputClipboardLost(GLFW_CLIPBOARD);
    }
    wl_data_source_destroy(wl_data_source);
}

static void
primary_selection_source_canceled(void *data UNUSED, struct zwp_primary_selection_source_v1 *primary_selection_source) {
    if (_glfw.wl.dataSourceForPrimarySelection == primary_selection_source) {
        _glfw.wl.dataSourceForPrimarySelection = NULL;
        _glfw.wl.primary_selection_copy_mime[0] = 0;
        _glfw_free_clipboard_data(&_glfw.primary);
        _glfwInputClipboardLost(GLFW_PRIMARY_SELECTION);
    }
    zwp_primary_selection_source_v1_destroy(primary_selection_source);
}

// KWin aborts if we don't define these even though they are not used for copy/paste
static void
dummy_data_source_target(void *data UNUSED, struct wl_data_source *wl_data_source UNUSED, const char *mime_type UNUSED) {}

static void
dummy_data_source_action(void *data UNUSED, struct wl_data_source *wl_data_source UNUSED, unsigned int dnd_action UNUSED) {}

static const struct wl_data_source_listener data_source_listener = {
    .send = _glfwSendClipboardText,
    .cancelled = data_source_canceled,
    .target = dummy_data_source_target,
    .action = dummy_data_source_action,
};

static const struct zwp_primary_selection_source_v1_listener primary_selection_source_listener = {
    .send = _glfwSendPrimarySelectionText,
    .cancelled = primary_selection_source_canceled,
};

// Getting data from clipboard and drops {{{
static void
destroy_drop_data(_GLFWWaylandDataOffer *offer) {
    for (size_t i = 0; i < offer->dd_count; i++) {
        if (offer->requested_drop_data[i].mime) free(offer->requested_drop_data[i].mime);
        if (offer->requested_drop_data[i].fd > -1) { safe_close(offer->requested_drop_data[i].fd); }
        if (offer->requested_drop_data[i].watch_id) removeWatch(&_glfw.wl.eventLoopData, offer->requested_drop_data[i].watch_id);
    }
    free(offer->requested_drop_data);
}

void
destroy_data_offer(_GLFWWaylandDataOffer *offer) {
    if (offer->id) {
        if (offer->is_primary) zwp_primary_selection_offer_v1_destroy(offer->id);
        else wl_data_offer_destroy(offer->id);
    }
    if (offer->mimes) {
        for (size_t i = 0; i < offer->mimes_count; i++) free((char *)offer->mimes[i]);
        free(offer->mimes);
    }
    free(offer->copy_mimes); // pointer array only; strings are owned by mimes[]
    if (offer->requested_drop_data) destroy_drop_data(offer);
    memset(offer, 0, sizeof(offer[0]));
}

// Reset the working copy of mimes so the next callback sees the full original
// list. Returns false on allocation failure.
static bool
reset_copy_mimes(_GLFWWaylandDataOffer *offer) {
    if (offer->mimes_count == 0) {
        offer->copy_mimes_count = 0;
        return true;
    }
    if (!offer->copy_mimes) {
        offer->copy_mimes = malloc(offer->mimes_count * sizeof(const char *));
        if (!offer->copy_mimes) return false;
    }
    memcpy(offer->copy_mimes, offer->mimes, offer->mimes_count * sizeof(const char *));
    offer->copy_mimes_count = offer->mimes_count;
    return true;
}

static void
mark_data_offer(_GLFWWaylandDataOffer *ans, void *id) {
    if (ans->id) destroy_data_offer(ans);
    for (size_t i = 0; i < arraysz(_glfw.wl.untyped_data_offers); i++) {
        _GLFWWaylandDataOffer *offer = _glfw.wl.untyped_data_offers + i;
        if (offer->id == id) {
            *ans = *offer;
            memset(offer, 0, sizeof(offer[0]));
            break;
        }
    }
}

static void
mark_selection_offer(void *data UNUSED, struct wl_data_device *data_device UNUSED, struct wl_data_offer *data_offer) {
    mark_data_offer(&_glfw.wl.clipboard_data_offer, data_offer);
}

static void
mark_primary_selection_offer(
    void *data UNUSED,
    struct zwp_primary_selection_device_v1 *primary_selection_device UNUSED,
    struct zwp_primary_selection_offer_v1 *primary_selection_offer) {
    mark_data_offer(&_glfw.wl.primary_data_offer, primary_selection_offer);
}

static void
add_offer_mimetype(_GLFWWaylandDataOffer *offer, const char *mime, bool is_self_offer) {
    if (is_self_offer) offer->is_self_offer = true;
    if (!offer->mimes || offer->mimes_count + 1 >= offer->mimes_capacity) {
        offer->mimes = realloc(offer->mimes, sizeof(char *) * (offer->mimes_capacity + 64));
        if (offer->mimes) offer->mimes_capacity += 64;
        else return;
    }
    offer->mimes[offer->mimes_count++] = _glfw_strdup(mime);
}

static _GLFWWaylandDataOffer *
data_offer_for_id(void *id) {
    for (size_t i = 0; i < arraysz(_glfw.wl.untyped_data_offers); i++) {
        _GLFWWaylandDataOffer *offer = _glfw.wl.untyped_data_offers + i;
        if (offer->id == id) return offer;
    }
    if (_glfw.wl.clipboard_data_offer.id == id) return &_glfw.wl.clipboard_data_offer;
    if (_glfw.wl.primary_data_offer.id == id) return &_glfw.wl.primary_data_offer;
    if (_glfw.wl.drop_data_offer.id == id) return &_glfw.wl.drop_data_offer;
    return NULL;
}

static void
add_generic_offer_mimetype(void *id, const char *mime, bool is_self_offer) {
    _GLFWWaylandDataOffer *offer = data_offer_for_id(id);
    if (offer) add_offer_mimetype(offer, mime, is_self_offer);
}

static void
handle_offer_mimetype(void *data UNUSED, struct wl_data_offer *id, const char *mime) {
    add_generic_offer_mimetype(id, mime, strcmp(mime, _glfw.wl.clipboard_copy_mime) == 0);
}

static void
handle_primary_selection_offer_mimetype(void *data UNUSED, struct zwp_primary_selection_offer_v1 *id, const char *mime) {
    add_generic_offer_mimetype(id, mime, strcmp(mime, _glfw.wl.primary_selection_copy_mime) == 0);
}

static void
data_offer_source_actions(void *data UNUSED, struct wl_data_offer *id, uint32_t actions) {
    _GLFWWaylandDataOffer *offer = data_offer_for_id(id);
    if (offer) offer->source_actions = actions;
}

static void
data_offer_action(void *data UNUSED, struct wl_data_offer *id, uint32_t action) {
    _GLFWWaylandDataOffer *offer = data_offer_for_id(id);
    if (offer) offer->dnd_action = action;
}

static const struct wl_data_offer_listener data_offer_listener = {
    .offer = handle_offer_mimetype,
    .source_actions = data_offer_source_actions,
    .action = data_offer_action,
};

static const struct zwp_primary_selection_offer_v1_listener primary_selection_offer_listener = {
    .offer = handle_primary_selection_offer_mimetype,
};

static void
handle_data_offer_generic(void *id, bool is_primary) {
    for (size_t i = 0; i < arraysz(_glfw.wl.untyped_data_offers); i++) {
        _GLFWWaylandDataOffer *offer = _glfw.wl.untyped_data_offers + i;
        if (offer->id == NULL) {
            offer->id = id;
            offer->is_primary = is_primary;
            return;
        }
    }
    if (is_primary) zwp_primary_selection_offer_v1_destroy(id);
    else wl_data_offer_destroy(id);
    _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland: too many untyped data offers");
}

static void
handle_data_offer(void *data UNUSED, struct wl_data_device *wl_data_device UNUSED, struct wl_data_offer *id) {
    handle_data_offer_generic(id, false);
    wl_data_offer_add_listener(id, &data_offer_listener, NULL);
}

static void
handle_primary_selection_offer(
    void *data UNUSED, struct zwp_primary_selection_device_v1 *zwp_primary_selection_device_v1 UNUSED, struct zwp_primary_selection_offer_v1 *id) {
    handle_data_offer_generic(id, true);
    zwp_primary_selection_offer_v1_add_listener(id, &primary_selection_offer_listener, NULL);
}

// Helper function to update drop state from callback results
static void
update_drop_state(_GLFWWaylandDataOffer *d, _GLFWwindow *window, const size_t accepted_count) {
    d->copy_mimes_count = accepted_count;
    bool accepted = accepted_count > 0;
    bool acceptance_changed = (accepted != d->drag_accepted);
    // The first entry in the accepted (sorted) copy is the preferred MIME.
    const char *new_preferred_mime = (accepted && d->copy_mimes) ? d->copy_mimes[0] : NULL;
    bool mime_changed = false;
    enum wl_data_device_manager_dnd_action preferred = WL_DATA_DEVICE_MANAGER_DND_ACTION_NONE;
    int allowed = 0;
    if (accepted && window->drop_operation.allowed) {
        if (window->drop_operation.allowed & GLFW_DRAG_OPERATION_GENERIC)
            allowed |= WL_DATA_DEVICE_MANAGER_DND_ACTION_COPY | WL_DATA_DEVICE_MANAGER_DND_ACTION_MOVE;
        if (window->drop_operation.allowed & GLFW_DRAG_OPERATION_COPY) allowed |= WL_DATA_DEVICE_MANAGER_DND_ACTION_COPY;
        if (window->drop_operation.allowed & GLFW_DRAG_OPERATION_MOVE) allowed |= WL_DATA_DEVICE_MANAGER_DND_ACTION_MOVE;
        switch (window->drop_operation.preferred) {
            case GLFW_DRAG_OPERATION_GENERIC: preferred = WL_DATA_DEVICE_MANAGER_DND_ACTION_COPY; break;
            case GLFW_DRAG_OPERATION_COPY: preferred = WL_DATA_DEVICE_MANAGER_DND_ACTION_COPY; break;
            case GLFW_DRAG_OPERATION_MOVE: preferred = WL_DATA_DEVICE_MANAGER_DND_ACTION_MOVE; break;
            case GLFW_DRAG_OPERATION_NONE: break;
        }
    }
    // Check if the preferred MIME changed
    if (d->mime_for_drop == NULL && new_preferred_mime != NULL) {
        mime_changed = true;
    } else if (d->mime_for_drop != NULL && new_preferred_mime == NULL) {
        mime_changed = true;
    } else if (d->mime_for_drop != NULL && new_preferred_mime != NULL) {
        mime_changed = (strcmp(d->mime_for_drop, new_preferred_mime) != 0);
    }
    const bool op_changed = preferred != d->preferred || allowed != d->allowed;

    if (acceptance_changed || mime_changed || op_changed) {
        d->drag_accepted = accepted;
        d->mime_for_drop = new_preferred_mime;
        d->preferred = preferred;
        d->allowed = allowed;
        wl_data_offer_accept(d->id, d->serial, d->mime_for_drop);
        wl_data_offer_set_actions(d->id, d->allowed, d->preferred);
    }
}

static void
update_drop_source_actions(_GLFWwindow *window, _GLFWWaylandDataOffer *offer) {
    window->drop_operation.source_actions = GLFW_DRAG_OPERATION_NONE;
    if (offer->source_actions & WL_DATA_DEVICE_MANAGER_DND_ACTION_COPY) window->drop_operation.source_actions |= GLFW_DRAG_OPERATION_COPY;
    if (offer->source_actions & WL_DATA_DEVICE_MANAGER_DND_ACTION_MOVE) window->drop_operation.source_actions |= GLFW_DRAG_OPERATION_MOVE;
    if (offer->source_actions & WL_DATA_DEVICE_MANAGER_DND_ACTION_ASK) window->drop_operation.source_actions |= GLFW_DRAG_OPERATION_GENERIC;
}

static void
drag_enter(
    void *data UNUSED,
    struct wl_data_device *wl_data_device UNUSED,
    uint32_t serial,
    struct wl_surface *surface,
    wl_fixed_t x,
    wl_fixed_t y,
    struct wl_data_offer *id) {
    debug_input("Drop entered\n");
    // an enter for a drag we started means the DND session is live
    _glfwWaylandConfirmDragSession();
    _GLFWWaylandDataOffer *offer = &_glfw.wl.drop_data_offer;
    mark_data_offer(offer, id);
    if (!offer->id) return;
    offer->is_self_offer = (_glfw.drag.window_id != 0);
    offer->surface = surface;
    offer->serial = serial;
    offer->drag_accepted = false;
    offer->mime_for_drop = NULL;
    _GLFWwindow *window = _glfw.windowListHead;
    while (window) {
        if (window->wl.surface == surface) {
            double xpos = wl_fixed_to_double(x);
            double ypos = wl_fixed_to_double(y);
            if (reset_copy_mimes(offer)) {
                update_drop_source_actions(window, offer);
                size_t mime_count = _glfwInputDropEvent(window, GLFW_DROP_ENTER, xpos, ypos, offer->copy_mimes, offer->copy_mimes_count, offer->is_self_offer);
                update_drop_state(offer, window, mime_count);
            }
            break;
        }
        window = window->next;
    }
}

static void
drag_leave(void *data UNUSED, struct wl_data_device *wl_data_device UNUSED) {
    debug_input("Drop left window\n");
    _GLFWWaylandDataOffer *offer = &_glfw.wl.drop_data_offer;
    if (offer->id) {
        _GLFWwindow *window = _glfw.windowListHead;
        while (window) {
            if (window->wl.surface == _glfw.wl.drop_data_offer.surface) {
                _glfwInputDropEvent(window, GLFW_DROP_LEAVE, 0, 0, NULL, 0, offer->is_self_offer);
                break;
            }
            window = window->next;
        }
        if (!offer->dropped) destroy_data_offer(offer);
    }
}

void
_glfwPlatformEndDrop(GLFWwindow *w, GLFWDragOperationType op) {
    _GLFWWaylandDataOffer *offer = &_glfw.wl.drop_data_offer;
    // The offer may belong to a newer drop on some other window
    if (!offer->id || offer->surface != ((_GLFWwindow *)w)->wl.surface) return;
    // Tell the source the drop was performed successfully, without this it
    // receives wl_data_source.cancelled instead of dnd_finished, so it
    // cannot tell the drop succeeded. The source treats the last negotiated
    // action as the action performed and the action cannot be changed after
    // the drop, so only finish if that is the action actually performed,
    // otherwise, for example, the source would delete data that was only
    // copied. finish is also a protocol error unless a MIME type was accepted.
    uint32_t performed = WL_DATA_DEVICE_MANAGER_DND_ACTION_NONE;
    switch (op) {
        case GLFW_DRAG_OPERATION_COPY: performed = WL_DATA_DEVICE_MANAGER_DND_ACTION_COPY; break;
        case GLFW_DRAG_OPERATION_MOVE: performed = WL_DATA_DEVICE_MANAGER_DND_ACTION_MOVE; break;
        default: break;
    }
    if (performed != WL_DATA_DEVICE_MANAGER_DND_ACTION_NONE && offer->dnd_action == performed && offer->dropped && !offer->is_primary && offer->mime_for_drop &&
        wl_data_offer_get_version(offer->id) >= WL_DATA_OFFER_FINISH_SINCE_VERSION) {
        debug_input("Drop finished with action: %u\n", offer->dnd_action);
        wl_data_offer_finish(offer->id);
    }
    destroy_data_offer(offer);
}

ssize_t
_glfwPlatformReadAvailableDropData(GLFWwindow *w, GLFWDropEvent *ev, char *buffer, size_t sz) {
    _GLFWwindow *window = (_GLFWwindow *)w;
    _GLFWWaylandDataOffer *offer = &_glfw.wl.drop_data_offer;
    if (!offer->id || offer->surface != window->wl.surface) return -ENOENT;
    int fd = (int)ev->xpos;
    for (size_t o = 0; o < offer->dd_count; o++) {
        if (offer->requested_drop_data[o].fd == fd) {
            ssize_t ret;
            do { ret = read(fd, buffer, sz); } while (ret < 0 && (errno == EINTR || errno == EAGAIN));
            if (ret <= 0) removeWatch(&_glfw.wl.eventLoopData, offer->requested_drop_data[o].watch_id);
            return ret < 0 ? -errno : ret;
        }
    }
    return -ENOENT;
}

static void
drop_data_available(int fd, int events UNUSED, void *data UNUSED) {
    _GLFWWaylandDataOffer *offer = &_glfw.wl.drop_data_offer;
    if (!offer->id) return;
    for (size_t o = 0; o < offer->dd_count; o++) {
        if (offer->requested_drop_data[o].fd == fd) {
            _GLFWwindow *window = _glfw.windowListHead;
            while (window) {
                if (window->wl.surface == offer->surface) {
                    const char *mimes[1] = {offer->requested_drop_data[o].mime};
                    _glfwInputDropEvent(window, GLFW_DROP_DATA_AVAILABLE, fd, 0, mimes, 1, offer->is_self_offer);
                    return;
                }
                window = window->next;
            }
            destroy_data_offer(offer);
        }
    }
}

static int
request_drop_data(_GLFWWaylandDataOffer *offer, const char *mime) {
    int pipefd[2];
    if (pipe2(pipefd, O_CLOEXEC | O_NONBLOCK) != 0) return errno;
    wl_data_offer_receive(offer->id, mime, pipefd[1]);
    safe_close(pipefd[1]);
    // Flush to ensure the compositor processes the receive request
    wl_display_flush(_glfw.wl.display);
    id_type watch_id = addWatch(&_glfw.wl.eventLoopData, pipefd[0], POLLIN | POLLERR | POLLHUP, true, drop_data_available, NULL);
    if (!watch_id) {
        safe_close(pipefd[0]);
        return ERANGE;
    }
    char *mt = _glfw_strdup(mime);
    if (!mt) {
        safe_close(pipefd[0]);
        removeWatch(&_glfw.wl.eventLoopData, watch_id);
        return ENOMEM;
    }
    if (!offer->requested_drop_data || offer->dd_count + 1 >= offer->dd_capacity) {
        const size_t newcap = offer->dd_capacity + 64;
        void *p = realloc(offer->requested_drop_data, sizeof(offer->requested_drop_data[0]) * newcap);
        if (!p) {
            safe_close(pipefd[0]);
            removeWatch(&_glfw.wl.eventLoopData, watch_id);
            free(mt);
            return ENOMEM;
        }
        offer->requested_drop_data = p;
        offer->dd_capacity = newcap;
    }
    offer->requested_drop_data[offer->dd_count].mime = mt;
    offer->requested_drop_data[offer->dd_count].watch_id = watch_id;
    offer->requested_drop_data[offer->dd_count].fd = pipefd[0];
    offer->dd_count++;
    return 0;
}

int
_glfwPlatformRequestDropData(_GLFWwindow *window UNUSED, const char *mime) {
    _GLFWWaylandDataOffer *offer = &_glfw.wl.drop_data_offer;
    if (offer->id) return request_drop_data(offer, mime);
    return EINVAL;
}

static void
drop(void *data UNUSED, struct wl_data_device *wl_data_device UNUSED) {
    debug_input("Drop dropped\n");
    _GLFWWaylandDataOffer *offer = &_glfw.wl.drop_data_offer;
    if (!offer->id) return;
    offer->dropped = true;
    _GLFWwindow *window = _glfw.windowListHead;
    while (window) {
        if (window->wl.surface == offer->surface) {
            if (reset_copy_mimes(offer)) {
                size_t num_accepted = _glfwInputDropEvent(window, GLFW_DROP_DROP, 0, 0, offer->copy_mimes, offer->copy_mimes_count, offer->is_self_offer);
                if (offer->copy_mimes) { // a self drop will cause this to be NULL as glfw.c calls end drop from within the drop event handler
                    // Do not call update_drop_state() here, the drop has happened, so the
                    // accepted MIME type and action are final. Changing them would make
                    // it impossible to report a successful drop via wl_data_offer.finish.
                    offer->copy_mimes_count = num_accepted;
                    for (size_t i = 0; i < num_accepted; i++) request_drop_data(offer, offer->copy_mimes[i]);
                }
            }
            break;
        }
        window = window->next;
    }
}

static void
motion(void *data UNUSED, struct wl_data_device *wl_data_device UNUSED, uint32_t time UNUSED, wl_fixed_t x, wl_fixed_t y) {
    debug_input("Drop moved\n");
    _GLFWWaylandDataOffer *offer = &_glfw.wl.drop_data_offer;
    if (!offer->id) return;
    _GLFWwindow *window = _glfw.windowListHead;
    while (window) {
        if (window->wl.surface == offer->surface) {
            double xpos = wl_fixed_to_double(x);
            double ypos = wl_fixed_to_double(y);
            if (reset_copy_mimes(offer)) {
                update_drop_source_actions(window, offer);
                size_t mime_count = _glfwInputDropEvent(window, GLFW_DROP_MOVE, xpos, ypos, offer->copy_mimes, offer->copy_mimes_count, offer->is_self_offer);
                update_drop_state(offer, window, mime_count);
            }
            break;
        }
        window = window->next;
    }
}

void
_glfwPlatformRequestDropUpdate(_GLFWwindow *window) {
    _GLFWWaylandDataOffer *d = &_glfw.wl.drop_data_offer;
    if (d->id && reset_copy_mimes(d)) {
        size_t mime_count = _glfwInputDropEvent(window, GLFW_DROP_STATUS_UPDATE, 0, 0, d->copy_mimes, d->copy_mimes_count, d->is_self_offer);
        update_drop_state(d, window, mime_count);
    }
}

static const struct wl_data_device_listener data_device_listener = {
    .data_offer = handle_data_offer,
    .selection = mark_selection_offer,
    .enter = drag_enter,
    .motion = motion,
    .drop = drop,
    .leave = drag_leave,
};

static const struct zwp_primary_selection_device_v1_listener primary_selection_device_listener = {
    .data_offer = handle_primary_selection_offer,
    .selection = mark_primary_selection_offer,
};
// }}}

void
_glfwSetupWaylandDataDevice(void) {
    _glfw.wl.dataDevice = wl_data_device_manager_get_data_device(_glfw.wl.dataDeviceManager, _glfw.wl.seat);
    if (_glfw.wl.dataDevice) wl_data_device_add_listener(_glfw.wl.dataDevice, &data_device_listener, NULL);
}

void
_glfwSetupWaylandPrimarySelectionDevice(void) {
    _glfw.wl.primarySelectionDevice = zwp_primary_selection_device_manager_v1_get_device(_glfw.wl.primarySelectionDeviceManager, _glfw.wl.seat);
    if (_glfw.wl.primarySelectionDevice)
        zwp_primary_selection_device_v1_add_listener(_glfw.wl.primarySelectionDevice, &primary_selection_device_listener, NULL);
}

static bool
_glfwEnsureDataDevice(void) {
    if (!_glfw.wl.dataDeviceManager) {
        _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland: Cannot use clipboard, data device manager is not ready");
        return false;
    }

    if (!_glfw.wl.dataDevice) {
        if (!_glfw.wl.seat) {
            _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland: Cannot use clipboard, seat is not ready");
            return false;
        }
        if (!_glfw.wl.dataDevice) {
            _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland: Cannot use clipboard, failed to create data device");
            return false;
        }
    }
    return true;
}

typedef void (*add_offer_func)(void *, const char *mime);


void
_glfwPlatformSetClipboard(GLFWClipboardType t) {
    _GLFWClipboardData *cd = NULL;
    void *data_source;
    add_offer_func f;
    if (t == GLFW_CLIPBOARD) {
        if (!_glfwEnsureDataDevice()) return;
        cd = &_glfw.clipboard;
        f = (add_offer_func)wl_data_source_offer;
        if (_glfw.wl.dataSourceForClipboard) wl_data_source_destroy(_glfw.wl.dataSourceForClipboard);
        _glfw.wl.dataSourceForClipboard = wl_data_device_manager_create_data_source(_glfw.wl.dataDeviceManager);
        if (!_glfw.wl.dataSourceForClipboard) {
            _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland: Cannot copy failed to create data source");
            return;
        }
        wl_data_source_add_listener(_glfw.wl.dataSourceForClipboard, &data_source_listener, NULL);
        data_source = _glfw.wl.dataSourceForClipboard;
    } else {
        if (!_glfw.wl.primarySelectionDevice) {
            static bool warned_about_primary_selection_device = false;
            if (!warned_about_primary_selection_device) {
                _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland: Cannot copy no primary selection device available");
                warned_about_primary_selection_device = true;
            }
            return;
        }
        cd = &_glfw.primary;
        f = (add_offer_func)zwp_primary_selection_source_v1_offer;
        if (_glfw.wl.dataSourceForPrimarySelection) zwp_primary_selection_source_v1_destroy(_glfw.wl.dataSourceForPrimarySelection);
        _glfw.wl.dataSourceForPrimarySelection = zwp_primary_selection_device_manager_v1_create_source(_glfw.wl.primarySelectionDeviceManager);
        if (!_glfw.wl.dataSourceForPrimarySelection) {
            _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland: Cannot copy failed to create primary selection source");
            return;
        }
        zwp_primary_selection_source_v1_add_listener(_glfw.wl.dataSourceForPrimarySelection, &primary_selection_source_listener, NULL);
        data_source = _glfw.wl.dataSourceForPrimarySelection;
    }
    update_copy_mime(t);
    f(data_source, (t == GLFW_CLIPBOARD) ? _glfw.wl.clipboard_copy_mime : _glfw.wl.primary_selection_copy_mime);
    for (size_t i = 0; i < cd->num_mime_types; i++) {
        if (strcmp(cd->mime_types[i], "text/plain") == 0) {
            f(data_source, "TEXT");
            f(data_source, "STRING");
            f(data_source, "UTF8_STRING");
            f(data_source, "text/plain;charset=utf-8");
        }
        f(data_source, cd->mime_types[i]);
    }
    if (t == GLFW_CLIPBOARD) {
        // According to some interpretations of the Wayland spec only the application that has keyboard focus can set the clipboard.
        // Hurray for the Wayland nanny state!
        //
        // However in wl-roots based compositors, using the serial from the keyboard enter event doesn't work. No clue what
        // the correct serial to use here is. Given this Wayland there probably isn't one. What a joke.
        // Bug report: https://github.com/kovidgoyal/kitty/issues/6890
        // Ironically one of the contributors to wl_roots claims the keyboard enter serial is the correct one to use:
        // https://emersion.fr/blog/2020/wayland-clipboard-drag-and-drop/
        // The Wayland spec itself says "serial number of the event that triggered this request"
        // https://wayland.freedesktop.org/docs/html/apa.html#protocol-spec-wl_data_device
        // So who the fuck knows. Just use the latest received serial and ask anybody that uses Wayland
        // to get their head examined.
        wl_data_device_set_selection(_glfw.wl.dataDevice, _glfw.wl.dataSourceForClipboard, _glfw.wl.serial);
    } else {
        // According to the Wayland spec we can only set the primary selection in response to a pointer button event
        // Hurray for the Wayland nanny state!
        zwp_primary_selection_device_v1_set_selection(_glfw.wl.primarySelectionDevice, _glfw.wl.dataSourceForPrimarySelection, _glfw.wl.pointer_serial);
    }
}

static bool
offer_has_mime(const _GLFWWaylandDataOffer *d, const char *mime) {
    for (unsigned i = 0; i < d->mimes_count; i++) {
        if (strcmp(d->mimes[i], mime) == 0) return true;
    }
    return false;
}

static const char *
plain_text_mime_for_offer(const _GLFWWaylandDataOffer *d) {
#define A(x) \
    if (offer_has_mime(d, x)) return x;
    A("text/plain;charset=utf-8");
    A("text/plain");
    A("UTF8_STRING");
    A("STRING");
    A("TEXT");
#undef A
    return NULL;
}

void
_glfwPlatformGetClipboard(GLFWClipboardType clipboard_type, const char *mime_type, GLFWclipboardwritedatafun write_data, void *object) {
    _GLFWWaylandDataOffer *d = clipboard_type == GLFW_PRIMARY_SELECTION ? &_glfw.wl.primary_data_offer : &_glfw.wl.clipboard_data_offer;
    if (!d->id) return;
    if (d->is_self_offer) {
        write_data(object, NULL, 1);
        return;
    }
    if (mime_type == NULL) {
        bool ok = true;
        for (size_t o = 0; o < d->mimes_count; o++) {
            const char *q = d->mimes[o];
            if (strchr(d->mimes[0], '/')) {
                if (is_our_clipboard_mime(q)) continue;
                if (strcmp(q, "text/plain;charset=utf-8") == 0) q = "text/plain";
            } else {
                if (strcmp(q, "UTF8_STRING") == 0 || strcmp(q, "STRING") == 0 || strcmp(q, "TEXT") == 0) q = "text/plain";
            }
            if (ok) ok = write_data(object, q, strlen(q));
        }
        return;
    }
    if (strcmp(mime_type, "text/plain") == 0) {
        mime_type = plain_text_mime_for_offer(d);
        if (!mime_type) return;
    }
    if (d->is_primary) {
        read_primary_selection_offer(d->id, mime_type, write_data, object);
    } else {
        read_clipboard_data_offer(d->id, mime_type, write_data, object);
    }
}

void
_glfwPlatformWindowContentsPresented(_GLFWwindow *window) {
    _glfwWaylandAfterBufferSwap(window);
}

void
_glfwPlatformGetRequiredInstanceExtensions(char **extensions) {
    if (!_glfw.vk.KHR_surface || !_glfw.vk.KHR_wayland_surface) return;

    extensions[0] = "VK_KHR_surface";
    extensions[1] = "VK_KHR_wayland_surface";
}

int
_glfwPlatformGetPhysicalDevicePresentationSupport(VkInstance instance, VkPhysicalDevice device, uint32_t queuefamily) {
    PFN_vkGetPhysicalDeviceWaylandPresentationSupportKHR vkGetPhysicalDeviceWaylandPresentationSupportKHR =
        (PFN_vkGetPhysicalDeviceWaylandPresentationSupportKHR)vkGetInstanceProcAddr(instance, "vkGetPhysicalDeviceWaylandPresentationSupportKHR");
    if (!vkGetPhysicalDeviceWaylandPresentationSupportKHR) {
        _glfwInputError(GLFW_API_UNAVAILABLE, "Wayland: Vulkan instance missing VK_KHR_wayland_surface extension");
        return VK_NULL_HANDLE;
    }

    return vkGetPhysicalDeviceWaylandPresentationSupportKHR(device, queuefamily, _glfw.wl.display);
}

VkResult
_glfwPlatformCreateWindowSurface(VkInstance instance, _GLFWwindow *window, const VkAllocationCallbacks *allocator, VkSurfaceKHR *surface) {
    VkResult err;
    VkWaylandSurfaceCreateInfoKHR sci;
    PFN_vkCreateWaylandSurfaceKHR vkCreateWaylandSurfaceKHR;

    vkCreateWaylandSurfaceKHR = (PFN_vkCreateWaylandSurfaceKHR)vkGetInstanceProcAddr(instance, "vkCreateWaylandSurfaceKHR");
    if (!vkCreateWaylandSurfaceKHR) {
        _glfwInputError(GLFW_API_UNAVAILABLE, "Wayland: Vulkan instance missing VK_KHR_wayland_surface extension");
        return VK_ERROR_EXTENSION_NOT_PRESENT;
    }

    memset(&sci, 0, sizeof(sci));
    sci.sType = VK_STRUCTURE_TYPE_WAYLAND_SURFACE_CREATE_INFO_KHR;
    sci.display = _glfw.wl.display;
    sci.surface = window->wl.surface;

    err = vkCreateWaylandSurfaceKHR(instance, &sci, allocator, surface);
    if (err) { _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland: Failed to create Vulkan surface: %s", _glfwGetVulkanResultString(err)); }

    return err;
}

static void
frame_handle_redraw(void *data, struct wl_callback *callback, uint32_t time UNUSED) {
    _GLFWwindow *window = (_GLFWwindow *)data;
    if (callback == window->wl.frameCallbackData.current_wl_callback) {
        window->wl.frameCallbackData.callback(window->wl.frameCallbackData.id);
        window->wl.frameCallbackData.current_wl_callback = NULL;
    }
    wl_callback_destroy(callback);
}

void
_glfwPlatformChangeCursorTheme(void) {
    glfw_wlc_destroy();
    // All standard cursors point into the now destroyed themes, so invalidate
    // them, they will be lazily re-loaded when next used.
    for (_GLFWcursor *c = _glfw.cursorListHead; c; c = c->next) {
        if (c->wl.scale >= 0) {
            c->wl.cursor = NULL;
            c->wl.scale = 0;
            c->wl.currentImage = 0;
        }
    }
    _GLFWwindow *w = _glfw.windowListHead;
    while (w) {
        setCursorImage(w, true);
        w = w->next;
    }
}

int
_glfwPlatformSetWindowBlur(_GLFWwindow *window, int blur_radius) {
    if (!window->wl.transparent) return 0;
    bool has_blur = window->wl.has_blur;
    bool new_has_blur = blur_radius > 0;
    if (new_has_blur != has_blur) {
        window->wl.has_blur = new_has_blur;
        update_regions(window);
    }
    return has_blur ? 1 : 0;
}

bool
_glfwPlatformGrabKeyboard(bool grab) {
    if (!_glfw.wl.keyboard_shortcuts_inhibit_manager) {
        _glfwInputError(GLFW_PLATFORM_ERROR, "The Wayland compositor does not implement inhibit-keyboard-shortcuts, cannot grab keyboard");
        return false;
    }
    for (_GLFWwindow *window = _glfw.windowListHead; window; window = window->next) inhibit_shortcuts_for(window, grab);
    return true;
}

//////////////////////////////////////////////////////////////////////////
//////                        GLFW native API                       //////
//////////////////////////////////////////////////////////////////////////

GLFWAPI struct wl_display *
glfwGetWaylandDisplay(void) {
    _GLFW_REQUIRE_INIT_OR_RETURN(NULL);
    return _glfw.wl.display;
}

GLFWAPI struct wl_surface *
glfwGetWaylandWindow(GLFWwindow *handle) {
    _GLFWwindow *window = (_GLFWwindow *)handle;
    assert(window != NULL);

    _GLFW_REQUIRE_INIT_OR_RETURN(NULL);
    return window->wl.surface;
}

GLFWAPI void
glfwWaylandActivateWindow(GLFWwindow *handle, const char *activation_token) {
    _GLFWwindow *window = (_GLFWwindow *)handle;
    _GLFW_REQUIRE_INIT();
    if (activation_token && activation_token[0] && _glfw.wl.xdg_activation_v1)
        xdg_activation_v1_activate(_glfw.wl.xdg_activation_v1, activation_token, window->wl.surface);
}

GLFWAPI void
glfwWaylandRunWithActivationToken(GLFWwindow *handle, GLFWactivationcallback cb, void *cb_data) {
    _GLFWwindow *window = (_GLFWwindow *)handle;
    _GLFW_REQUIRE_INIT();
    get_activation_token(window, _glfw.wl.input_serial, cb, cb_data);
}

GLFWAPI int
glfwGetNativeKeyForName(const char *keyName, bool caseSensitive) {
    return glfw_xkb_keysym_from_name(keyName, caseSensitive);
}

GLFWAPI void
glfwRequestWaylandFrameEvent(GLFWwindow *handle, unsigned long long id, void (*callback)(unsigned long long id)) {
    _GLFWwindow *window = (_GLFWwindow *)handle;
    static const struct wl_callback_listener frame_listener = {.done = frame_handle_redraw};
    if (window->wl.frameCallbackData.current_wl_callback) wl_callback_destroy(window->wl.frameCallbackData.current_wl_callback);
    if (window->wl.waiting_for_swap_to_commit) {
        callback(id);
        window->wl.frameCallbackData.id = 0;
        window->wl.frameCallbackData.callback = NULL;
        window->wl.frameCallbackData.current_wl_callback = NULL;
    } else {
        window->wl.frameCallbackData.id = id;
        window->wl.frameCallbackData.callback = callback;
        window->wl.frameCallbackData.current_wl_callback = wl_surface_frame(window->wl.surface);
        if (window->wl.frameCallbackData.current_wl_callback) {
            wl_callback_add_listener(window->wl.frameCallbackData.current_wl_callback, &frame_listener, window);
            commit_window_surface_if_safe(window);
        }
    }
}

GLFWAPI unsigned long long
glfwDBusUserNotify(const GLFWDBUSNotificationData *n, GLFWDBusnotificationcreatedfun callback, void *data) {
    return glfw_dbus_send_user_notification(n, callback, data);
}

GLFWAPI void
glfwDBusSetUserNotificationHandler(GLFWDBusnotificationactivatedfun handler) {
    glfw_dbus_set_user_notification_activated_handler(handler);
}

GLFWAPI bool
glfwDBusMonitorSessionState(GLFWDBussessionstatefun callback) {
    return glfw_dbus_monitor_session_state(callback);
}

GLFWAPI bool
glfwWaylandSetTitlebarColor(GLFWwindow *handle, uint32_t color, bool use_system_color) {
    _GLFWwindow *window = (_GLFWwindow *)handle;
    if (!window->wl.decorations.serverSide) {
        csd_set_titlebar_color(window, color, use_system_color);
        return true;
    }
    return false;
}

GLFWAPI void
glfwWaylandRedrawCSDWindowTitle(GLFWwindow *handle) {
    _GLFWwindow *window = (_GLFWwindow *)handle;
    if (csd_change_title(window)) commit_window_surface_if_safe(window);
}

static void
update_titlebar_height(_GLFWwindow *window) {
    const unsigned old_height = window->wl.decorations.metrics.visible_titlebar_height;
    csd_initialize_metrics(window);
    if (old_height == window->wl.decorations.metrics.visible_titlebar_height) return;
    if (!csd_should_window_be_decorated(window) || window->wl.decorations.titlebar_hidden) return;
    // Floating windows keep their content size and grow/shrink, docked windows
    // must keep the size the compositor gave them, so the content changes size.
    int32_t width = window->wl.width;
    int32_t height = window->wl.height + (int32_t)window->wl.decorations.metrics.visible_titlebar_height;
    if (window->wl.current.toplevel_states & TOPLEVEL_STATE_DOCKED) height = window->wl.height + (int32_t)old_height;
    csd_set_window_geometry(window, &width, &height);
    height = MAX(1, height);
    if (height != window->wl.height) {
        _glfwInputWindowSize(window, width, height);
        window->wl.height = height;
        resizeFramebuffer(window);
        _glfwInputWindowDamage(window);
    }
    inform_compositor_of_window_geometry(window, "TitlebarSettings");
}

void
_glfwPlatformTitlebarSettingsChanged(void) {
    for (_GLFWwindow *w = _glfw.windowListHead; w; w = w->next) {
        w->wl.decorations.pressed_button = TITLEBAR_BUTTON_NONE;
        w->wl.decorations.close.hovered = w->wl.decorations.maximize.hovered = w->wl.decorations.minimize.hovered = false;
        update_titlebar_height(w);
        if (csd_change_title(w)) commit_window_surface_if_safe(w);
    }
}

GLFWAPI void
glfwWaylandSetTitlebarHidden(GLFWwindow *handle, bool hidden) {
    _GLFWwindow *window = (_GLFWwindow *)handle;
    if (window->wl.decorations.titlebar_hidden != hidden) {
        window->wl.decorations.titlebar_hidden = hidden;
        setXdgDecorations(window);
        inform_compositor_of_window_geometry(window, "SetTitlebarHidden");
        commit_window_surface_if_safe(window);
    }
}

const GLFWLayerShellConfig *
_glfwPlatformGetLayerShellConfig(_GLFWwindow *window) {
    return &window->wl.layer_shell.config;
}

GLFWAPI bool
glfwIsLayerShellSupported(void) {
    return _glfw.wl.zwlr_layer_shell_v1 != NULL;
}

GLFWAPI bool
glfwWaylandIsWindowFullyCreated(GLFWwindow *handle) {
    return handle != NULL && ((_GLFWwindow *)handle)->wl.window_fully_created;
}

void
_glfwPlatformInputColorScheme(GLFWColorScheme appearance UNUSED) {
    _GLFWwindow *window = _glfw.windowListHead;
    while (window) {
        glfwWaylandRedrawCSDWindowTitle((GLFWwindow *)window);
        window = window->next;
    }
}

GLFWAPI bool
glfwWaylandBeep(GLFWwindow *handle) {
    if (!_glfw.wl.xdg_system_bell_v1) return false;
    _GLFWwindow *window = (_GLFWwindow *)handle;
    xdg_system_bell_v1_ring(_glfw.wl.xdg_system_bell_v1, window ? window->wl.surface : NULL);
    return true;
}

// Drag source {{{

static void
map_drag_toplevel(void) {
    struct wl_buffer *buf = _glfw.wl.drag.toplevel_buffer;
    if (buf) {
        wl_surface_attach(_glfw.wl.drag.drag_icon, buf, 0, 0);
        wl_surface_damage(_glfw.wl.drag.drag_icon, 0, 0, INT32_MAX, INT32_MAX);
        _glfw.wl.drag.toplevel_buffer = NULL;
        debug_input("Drag toplevel icon buffer attached\n");
    }
    if (_glfw.wl.drag.drag_icon) wl_surface_commit(_glfw.wl.drag.drag_icon);
    if (buf) wl_buffer_destroy(buf);
}

static void
drag_toplevel_xdg_surface_configure(void *data UNUSED, struct xdg_surface *surface, uint32_t serial) {
    debug_input("Drag toplevel surface configured\n");
    xdg_surface_ack_configure(surface, serial);
    if (_glfw.wl.drag.start_confirmation && !_glfw.wl.drag.session_confirmed) {
        // The compositor has not yet proven that it accepted start_drag. If
        // it silently ignored it (stale implicit grab serial), committing a
        // buffer now would map the toplevel as a stray regular window that
        // nothing ever destroys. Defer mapping until the session is
        // confirmed; if it never is, the toplevel is destroyed unmapped.
        debug_input("Deferring drag toplevel map until drag session is confirmed\n");
        _glfw.wl.drag.toplevel_map_deferred = true;
        return;
    }
    map_drag_toplevel();
}

static const struct xdg_surface_listener drag_toplevel_xdg_surface_listener = {
    .configure = drag_toplevel_xdg_surface_configure,
};

static void
drag_toplevel_configure(void *data UNUSED, struct xdg_toplevel *toplevel UNUSED, int32_t width UNUSED, int32_t height UNUSED, struct wl_array *states UNUSED) {}
static void
drag_toplevel_close(void *data UNUSED, struct xdg_toplevel *toplevel UNUSED) {}
#ifdef XDG_TOPLEVEL_WM_CAPABILITIES_SINCE_VERSION
static void
drag_toplevel_configure_bounds(void *data UNUSED, struct xdg_toplevel *toplevel UNUSED, int32_t width UNUSED, int32_t height UNUSED) {}
static void
drag_toplevel_wm_capabilities(void *data UNUSED, struct xdg_toplevel *toplevel UNUSED, struct wl_array *caps UNUSED) {}
#endif
static const struct xdg_toplevel_listener drag_toplevel_listener = {
    .configure = drag_toplevel_configure,
    .close = drag_toplevel_close,
#ifdef XDG_TOPLEVEL_WM_CAPABILITIES_SINCE_VERSION
    .configure_bounds = drag_toplevel_configure_bounds,
    .wm_capabilities = drag_toplevel_wm_capabilities,
#endif
};

static void
cancel_drag2(GLFWDragEventType type, bool maybe_a_cancel) {
    _GLFWwindow *window = _glfwWindowForId(_glfw.drag.window_id);
    if (window) {
        GLFWDragEvent ev = {.type = type, .drop_maybe_a_cancel = maybe_a_cancel};
        _glfwInputDragSourceRequest(window, &ev);
    }
    _glfwFreeDragSourceData();
}

static void
cancel_drag(GLFWDragEventType type) {
    cancel_drag2(type, false);
}

void
_glfwWaylandConfirmDragSession(void) {
    // Called on receipt of any compositor event that can only happen when a
    // DND session is actually live: the start_drag was not silently dropped.
    if (!_glfw.wl.drag.source || _glfw.wl.drag.session_confirmed) return;
    _glfw.wl.drag.session_confirmed = true;
    debug_input("Drag session confirmed as started by compositor\n");
    if (_glfw.wl.drag.toplevel_map_deferred) {
        _glfw.wl.drag.toplevel_map_deferred = false;
        map_drag_toplevel();
    }
}

static const struct wl_callback_listener drag_start_confirmation_listener;

static void
drag_start_confirmation_handle_done(void *data UNUSED, struct wl_callback *callback, uint32_t cb_data UNUSED) {
    if (callback != _glfw.wl.drag.start_confirmation) {
        // stale callback from a drag that was already cleaned up
        wl_callback_destroy(callback);
        return;
    }
    _glfw.wl.drag.start_confirmation = NULL;
    wl_callback_destroy(callback);
    if (_glfw.wl.drag.session_confirmed) return;
    // The compositor processed start_drag before this sync callback. An
    // accepted start_drag should produce events that are ordered before this
    // sync (pointer leave, data device enter, data source events, or drag icon
    // wl_surface.enter). Some compositors (e.g. niri) send the confirmation
    // event one roundtrip later than the sync. Use pointer_button_count to
    // distinguish: if the button is still held the DND implicit grab (which
    // sends pointer leave, resetting the count to 0) hasn't fired yet, so
    // retry a few times. If the button has already been released (count == 0)
    // there is no active grab and the compositor definitely ignored start_drag.
    if (_glfw.wl.pointer_button_count > 0 && _glfw.wl.drag.sync_retries < 3) {
        _glfw.wl.drag.sync_retries++;
        debug_input("Drag session not yet confirmed, button still held; retrying sync (%u/3)\n", _glfw.wl.drag.sync_retries);
        _glfw.wl.drag.start_confirmation = wl_display_sync(_glfw.wl.display);
        if (_glfw.wl.drag.start_confirmation) wl_callback_add_listener(_glfw.wl.drag.start_confirmation, &drag_start_confirmation_listener, NULL);
        return;
    }
    // Without this detection the data source would never receive any event,
    // leaking the drag state forever and orphaning the drag toplevel as a
    // stray window.
    _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland: start_drag was silently ignored by the compositor, cancelling drag");
    cancel_drag(GLFW_DRAG_CANCELLED);
}

static const struct wl_callback_listener drag_start_confirmation_listener = {
    .done = drag_start_confirmation_handle_done,
};

static void
drag_icon_surface_handle_enter(void *data UNUSED, struct wl_surface *surface UNUSED, struct wl_output *output UNUSED) {
    // The compositor maps the drag icon surface to an output only when the
    // DND session is live. Some compositors (e.g. niri) don't send a pointer
    // leave or data device enter when accepting start_drag; this enter event
    // on the drag icon is the only signal they provide.
    _glfwWaylandConfirmDragSession();
}

static void
drag_icon_surface_handle_leave(void *data UNUSED, struct wl_surface *surface UNUSED, struct wl_output *output UNUSED) {}

#ifdef WL_SURFACE_PREFERRED_BUFFER_SCALE_SINCE_VERSION
static void
drag_icon_surface_handle_preferred_buffer_scale(void *data UNUSED, struct wl_surface *surface UNUSED, int32_t scale UNUSED) {}

static void
drag_icon_surface_handle_preferred_buffer_transform(void *data UNUSED, struct wl_surface *surface UNUSED, uint32_t transform UNUSED) {}
#endif

static const struct wl_surface_listener drag_icon_surface_listener = {
    .enter = drag_icon_surface_handle_enter,
    .leave = drag_icon_surface_handle_leave,
#ifdef WL_SURFACE_PREFERRED_BUFFER_SCALE_SINCE_VERSION
    .preferred_buffer_scale = &drag_icon_surface_handle_preferred_buffer_scale,
    .preferred_buffer_transform = &drag_icon_surface_handle_preferred_buffer_transform,
#endif
};

#define dr _glfw.wl.drag.data_requests[i]

static void
finish_drag_write(size_t i) {
    if (dr.watch_id) removeWatch(&_glfw.wl.eventLoopData, dr.watch_id);
    dr.watch_id = 0;
    if (dr.fd > -1) safe_close(dr.fd);
    dr.fd = -1;
    free(dr.pending_data);
    dr.pending_data = NULL;
    dr.sz = 0;
    dr.offset = 0;
    free((void *)dr.mime_type);
    dr.mime_type = NULL;
}

static ssize_t
write_as_much_as_possible(int fd, const char *data, size_t sz) {
    size_t ans = 0;
    while (ans < sz) {
        ssize_t ret = write(fd, data + ans, sz - ans);
        if (ret < 0) {
            if (errno == EINTR) continue;
            if (errno == EAGAIN) return ans;
            return ret;
        }
        ans += ret;
    }
    return ans;
}

static void
send_drag_data(_GLFWwindow *window, size_t i) {
    ssize_t ret;
    // Find the item matching the mime type for this data request.
    // We cannot use i directly to index _glfw.drag.items because the compositor
    // may call drag_source_send multiple times (once per target entered), making
    // data_requests grow independently of the items array.
    size_t item_idx = _glfw.drag.item_count; // sentinel: not found
    for (size_t j = 0; j < _glfw.drag.item_count; j++) {
        if (dr.mime_type && _glfw.drag.items[j].mime_type && strcmp(_glfw.drag.items[j].mime_type, dr.mime_type) == 0) {
            item_idx = j;
            break;
        }
    }
    if (item_idx == _glfw.drag.item_count) {
        _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland: compositor requested data for unrecognised MIME type: %s", dr.mime_type ? dr.mime_type : "(null)");
    }
    bool has_preset_data = item_idx < _glfw.drag.item_count && _glfw.drag.items[item_idx].data_size > 0;
    // On write error, only close this pipe; do NOT destroy the wl_data_source
    // since the compositor must send cancelled/dnd_finished before that is safe.
#define on_fail                                                                                                                \
    _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland: failed to write drag source data to pipe with error: %s", strerror(errno)); \
    finish_drag_write(i);                                                                                                      \
    return;

    if (dr.sz > dr.offset) {
        ret = write_as_much_as_possible(dr.fd, dr.pending_data + dr.offset, dr.sz - dr.offset);
        if (ret < 0) {
            on_fail;
        } else {
            dr.offset += ret;
            if (dr.offset >= dr.sz) {
                free(dr.pending_data);
                dr.pending_data = NULL;
                dr.sz = 0;
                dr.offset = 0;
                if (has_preset_data) finish_drag_write(i);
            }
        }
    } else if (has_preset_data) {
        ret = write_as_much_as_possible(dr.fd, _glfw.drag.items[item_idx].optional_data, _glfw.drag.items[item_idx].data_size);
        if (ret < 0) {
            on_fail;
        } else {
            if ((size_t)ret >= _glfw.drag.items[item_idx].data_size) {
                finish_drag_write(i);
            } else {
                void *pending = malloc(_glfw.drag.items[item_idx].data_size - ret);
                if (!pending) {
                    errno = ENOMEM;
                    on_fail;
                } else {
                    dr.pending_data = pending;
                    dr.sz = _glfw.drag.items[item_idx].data_size - ret;
                    dr.offset = 0;
                    memcpy(pending, _glfw.drag.items[item_idx].optional_data + ret, dr.sz);
                }
            }
        }
    } else {
        GLFWDragEvent ev = {.type = GLFW_DRAG_DATA_REQUEST, .mime_type = dr.mime_type};
        _glfwInputDragSourceRequest(window, &ev);
        if (ev.err_num) {
            if (ev.err_num == EAGAIN) {
                removeWatch(&_glfw.wl.eventLoopData, dr.watch_id);
                dr.watch_id = 0;
            } else {
                finish_drag_write(i);
                return;
            }
        } else {
            if (ev.data_sz) {
                ret = write_as_much_as_possible(dr.fd, ev.data, ev.data_sz);
                if (ret >= 0 && (size_t)ret < ev.data_sz) {
                    void *pending = malloc(ev.data_sz - ret);
                    if (!pending) {
                        ret = -1;
                    } else {
                        dr.pending_data = pending;
                        dr.sz = ev.data_sz - ret;
                        dr.offset = 0;
                        memcpy(pending, ev.data + ret, dr.sz);
                    }
                }
                _glfwInputDragSourceRequest(window, &ev);
                if (ret < 0) { on_fail; }
            } else finish_drag_write(i);
        }
    }
#undef on_fail
}

static void
ready_for_drag_data(int fd, int events UNUSED, void *data UNUSED) {
    _GLFWwindow *window = _glfwWindowForId(_glfw.drag.window_id);
    if (!window) {
        _glfwFreeDragSourceData();
        return;
    }
    for (size_t i = 0; i < _glfw.wl.drag.count; i++) {
        if (dr.fd == fd) {
            send_drag_data(window, i);
            break;
        }
    }
}

static GLFWid
add_drag_watch(int fd) {
    return addWatch(&_glfw.wl.eventLoopData, fd, POLLOUT | POLLERR | POLLHUP, true, ready_for_drag_data, NULL);
}

int
_glfwPlatformChangeDragImage(const GLFWimage *thumbnail) {
    if (!thumbnail || !thumbnail->pixels) return 0;
    struct wl_buffer *icon_buffer = createShmBuffer(thumbnail, false, true);
    if (!icon_buffer) return ENOMEM;
    _GLFWwindow *window = _glfwWindowForId(_glfw.drag.window_id);
    if (_glfw.wl.drag.drag_viewport) {
        double f_scale = window ? _glfwWaylandWindowScale(window) : 1.0;
        int logical_width = (int)(thumbnail->width / f_scale);
        int logical_height = (int)(thumbnail->height / f_scale);
        wp_viewport_set_destination(_glfw.wl.drag.drag_viewport, logical_width, logical_height);
    } else {
        int scale = window ? _glfwWaylandIntegerWindowScale(window) : 1;
        wl_surface_set_buffer_scale(_glfw.wl.drag.drag_icon, scale);
    }
    wl_surface_attach(_glfw.wl.drag.drag_icon, icon_buffer, 0, 0);
    wl_surface_damage(_glfw.wl.drag.drag_icon, 0, 0, INT32_MAX, INT32_MAX);
    wl_surface_commit(_glfw.wl.drag.drag_icon);
    wl_buffer_destroy(icon_buffer);
    return 0;
}

int
_glfwPlatformDragDataReady(const char *mime_type, const char *data UNUSED, size_t sz UNUSED, int type UNUSED) {
    for (size_t i = 0; i < _glfw.wl.drag.count; i++) {
        if (dr.mime_type && dr.fd > -1 && strcmp(dr.mime_type, mime_type) == 0) {
            if (!dr.watch_id) dr.watch_id = add_drag_watch(dr.fd);
        }
    }
    return 0;
}

static void
drag_source_send(void *data UNUSED, struct wl_data_source *source UNUSED, const char *mime_type, int fd) {
    debug_input("Drag source data request received for MIME: %s on fd: %d\n", mime_type, fd);
    _GLFWwindow *window = _glfwWindowForId(_glfw.drag.window_id);
#define abort()                       \
    safe_close(fd);                   \
    cancel_drag(GLFW_DRAG_CANCELLED); \
    return
    if (!window) { abort(); }
    int flags = fcntl(fd, F_GETFL);
    if (flags < 0 || fcntl(fd, F_SETFL, flags | O_NONBLOCK) != 0) { abort(); }
    mime_type = _glfw_strdup(mime_type);
    if (!mime_type) { abort(); }
    if (!_glfw.wl.drag.data_requests || _glfw.wl.drag.capacity <= _glfw.wl.drag.count + 1) {
        _glfw.wl.drag.capacity = MAX(8u, _glfw.wl.drag.capacity * 2);
        if (!(_glfw.wl.drag.data_requests = realloc(_glfw.wl.drag.data_requests, sizeof(_glfw.wl.drag.data_requests[0]) * _glfw.wl.drag.capacity))) { abort(); }
    }
    const size_t i = _glfw.wl.drag.count++;
    memset(&dr, 0, sizeof(_glfw.wl.drag.data_requests[0]));
    dr.mime_type = mime_type;
    dr.fd = fd;
    dr.watch_id = add_drag_watch(fd);
#undef abort
}

#undef dr
static void
drag_source_target(void *data UNUSED, struct wl_data_source *source UNUSED, const char *mime_type) {
    debug_input("Drag source accepted MIME type: %s\n", mime_type);
    _glfwWaylandConfirmDragSession();
    _GLFWwindow *window = _glfwWindowForId(_glfw.drag.window_id);
    if (window) {
        GLFWDragEvent ev = {.type = GLFW_DRAG_ACCEPTED, .mime_type = mime_type};
        _glfwInputDragSourceRequest(window, &ev);
    } else cancel_drag(GLFW_DRAG_CANCELLED);
}

static void
drag_source_action(void *data UNUSED, struct wl_data_source *source UNUSED, uint32_t dnd_action) {
    debug_input("Drag source action changed: %d\n", dnd_action);
    _glfwWaylandConfirmDragSession();
    _GLFWwindow *window = _glfwWindowForId(_glfw.drag.window_id);
    if (window) {
        GLFWDragOperationType op = GLFW_DRAG_OPERATION_GENERIC;
        switch (dnd_action) {
            case WL_DATA_DEVICE_MANAGER_DND_ACTION_NONE: op = 0; break;
            case WL_DATA_DEVICE_MANAGER_DND_ACTION_COPY: op = GLFW_DRAG_OPERATION_COPY; break;
            case WL_DATA_DEVICE_MANAGER_DND_ACTION_MOVE: op = GLFW_DRAG_OPERATION_MOVE; break;
        }
        _glfw.wl.drag.action = op;
        GLFWDragEvent ev = {.type = GLFW_DRAG_ACTION_CHANGED, .action = op};
        _glfwInputDragSourceRequest(window, &ev);
    } else cancel_drag(GLFW_DRAG_CANCELLED);
}

static void
drag_source_dnd_drop_performed(void *data UNUSED, struct wl_data_source *source UNUSED) {
    debug_input("Drag source drop performed\n");
    _glfwWaylandConfirmDragSession();
    _GLFWwindow *window = _glfwWindowForId(_glfw.drag.window_id);
    if (window) {
        GLFWDragEvent ev = {.type = GLFW_DRAG_DROPPED};
        _glfwInputDragSourceRequest(window, &ev);
    } else cancel_drag(GLFW_DRAG_CANCELLED);
}

static void
drag_source_dnd_finished(void *data UNUSED, struct wl_data_source *source UNUSED) {
    debug_input("Drag source finished\n");
    _GLFWwindow *window = _glfwWindowForId(_glfw.drag.window_id);
    if (window) {
        // dnd_finished is only sent once the target has called
        // wl_data_offer.finish, which it does after successfully performing
        // the drop, and the last action event is the action it performed.
        GLFWDragEvent ev = {.type = GLFW_DRAG_FINSHED, .action = _glfw.wl.drag.action, .action_confirmed = true};
        _glfwInputDragSourceRequest(window, &ev);
    }
    _glfwFreeDragSourceData();
}

static void
drag_source_cancelled(void *data UNUSED, struct wl_data_source *source UNUSED) {
    // Uber competent Wayland people contravene their own spec and make it
    // impossible to distinguish between drag cancelled and dropped but not
    // accepted. https://gitlab.freedesktop.org/wayland/wayland/-/issues/140
    // so we assume this is a drop unless we are in top-level mode. Sigh.
    if (_glfw.wl.drag.toplevel_xdg_toplevel) {
        debug_input("Drag source cancelled\n");
        cancel_drag(GLFW_DRAG_CANCELLED);
    } else {
        debug_input("Drag source cancelled or dropped on something that doesnt accept it\n");
        cancel_drag2(GLFW_DRAG_DROPPED, true);
    }
}


static const struct wl_data_source_listener drag_source_listener = {
    .send = drag_source_send,
    .cancelled = drag_source_cancelled,
    .target = drag_source_target,
    .action = drag_source_action,
    .dnd_drop_performed = drag_source_dnd_drop_performed,
    .dnd_finished = drag_source_dnd_finished,
};

void
_glfwPlatformCancelDrag(_GLFWwindow *window UNUSED) {
    if (!_glfw.drag.window_id) return;
    cancel_drag(GLFW_DRAG_CANCELLED);
}

void
_glfwPlatformFreeDragSourceData(void) {
    if (_glfw.wl.drag.start_confirmation) wl_callback_destroy(_glfw.wl.drag.start_confirmation);
    if (_glfw.wl.drag.drag_viewport) wp_viewport_destroy(_glfw.wl.drag.drag_viewport);
    if (_glfw.wl.drag.toplevel_drag) xdg_toplevel_drag_v1_destroy(_glfw.wl.drag.toplevel_drag);
    if (_glfw.wl.drag.toplevel_buffer) wl_buffer_destroy(_glfw.wl.drag.toplevel_buffer);
    if (_glfw.wl.drag.toplevel_xdg_toplevel) xdg_toplevel_destroy(_glfw.wl.drag.toplevel_xdg_toplevel);
    if (_glfw.wl.drag.toplevel_xdg_surface) xdg_surface_destroy(_glfw.wl.drag.toplevel_xdg_surface);
    if (_glfw.wl.drag.drag_icon) wl_surface_destroy(_glfw.wl.drag.drag_icon);
    if (_glfw.wl.drag.source) wl_data_source_destroy(_glfw.wl.drag.source);
    if (_glfw.wl.drag.data_requests) {
        for (size_t i = 0; i < _glfw.wl.drag.count; i++) {
            free((void *)_glfw.wl.drag.data_requests[i].mime_type);
            free(_glfw.wl.drag.data_requests[i].pending_data);
            if (_glfw.wl.drag.data_requests[i].watch_id) removeWatch(&_glfw.wl.eventLoopData, _glfw.wl.drag.data_requests[i].watch_id);
            if (_glfw.wl.drag.data_requests[i].fd > -1) { safe_close(_glfw.wl.drag.data_requests[i].fd); }
        }
        free(_glfw.wl.drag.data_requests);
    }
    memset(&_glfw.wl.drag, 0, sizeof(_glfw.wl.drag));
}

int
_glfwPlatformStartDrag(_GLFWwindow *window, const GLFWimage *thumbnail) {
    if (!_glfw.wl.dataDeviceManager) {
        _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland: Data device manager not available");
        return ENOTSUP;
    }

    if (!_glfw.wl.dataDevice) {
        _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland: Data device not available");
        return ENOTSUP;
    }

    if (_glfw.wl.pointer_button_count == 0) {
        // start_drag requires the serial of an active pointer implicit grab,
        // without one the compositor silently ignores the request and the
        // data source never receives any events, so fail early instead.
        // This can happen as drags are started asynchronously and the button
        // may have been released by the time we get here. EPERM matches what
        // start_window_drag() in kitty/glfw.c reports for this situation.
        _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland: Refusing to start drag without an active pointer implicit grab");
        return EPERM;
    }

    // Create the data source
    _glfw.wl.drag.source = wl_data_device_manager_create_data_source(_glfw.wl.dataDeviceManager);
    if (!_glfw.wl.drag.source) {
        _glfwInputError(GLFW_PLATFORM_ERROR, "Wayland: Failed to create data source for drag");
        return ENOMEM;
    }

    // Set the DND action based on operation type (bitfield)
    uint32_t wl_actions = 0;
    int operations = _glfw.drag.operations;
    if (operations & GLFW_DRAG_OPERATION_COPY) wl_actions |= WL_DATA_DEVICE_MANAGER_DND_ACTION_COPY;
    if (operations & GLFW_DRAG_OPERATION_MOVE) wl_actions |= WL_DATA_DEVICE_MANAGER_DND_ACTION_MOVE;
    if (operations & GLFW_DRAG_OPERATION_GENERIC) wl_actions |= WL_DATA_DEVICE_MANAGER_DND_ACTION_COPY | WL_DATA_DEVICE_MANAGER_DND_ACTION_MOVE;
    wl_data_source_set_actions(_glfw.wl.drag.source, wl_actions);

    for (size_t i = 0; i < _glfw.drag.item_count; i++) wl_data_source_offer(_glfw.wl.drag.source, _glfw.drag.items[i].mime_type);
    wl_data_source_add_listener(_glfw.wl.drag.source, &drag_source_listener, NULL);

    struct wl_buffer *icon_buffer = NULL;

    // Set up the drag icon surface if thumbnail is provided
    if (thumbnail && thumbnail->pixels) {
        _glfw.wl.drag.drag_icon = wl_compositor_create_surface(_glfw.wl.compositor);
        if (!_glfw.wl.drag.drag_icon) return ENOMEM;
        wl_surface_add_listener(_glfw.wl.drag.drag_icon, &drag_icon_surface_listener, NULL);
        icon_buffer = createShmBuffer(thumbnail, false, true);
        if (!icon_buffer) return ENOMEM;
        if (_glfw.wl.wp_viewporter) {
            double f_scale = _glfwWaylandWindowScale(window);
            int logical_width = (int)(thumbnail->width / f_scale);
            int logical_height = (int)(thumbnail->height / f_scale);
            _glfw.wl.drag.drag_viewport = wp_viewporter_get_viewport(_glfw.wl.wp_viewporter, _glfw.wl.drag.drag_icon);
            wp_viewport_set_destination(_glfw.wl.drag.drag_viewport, logical_width, logical_height);
        } else {
            int scale = _glfwWaylandIntegerWindowScale(window);
            wl_surface_set_buffer_scale(_glfw.wl.drag.drag_icon, scale);
        }

        if (_glfw.drag.needs_toplevel_on_wayland && _glfw.wl.xdg_toplevel_drag_manager_v1) {
            // get_xdg_toplevel_drag must be called before start_drag per protocol spec
            _glfw.wl.drag.toplevel_drag = xdg_toplevel_drag_manager_v1_get_xdg_toplevel_drag(_glfw.wl.xdg_toplevel_drag_manager_v1, _glfw.wl.drag.source);
            if (!_glfw.wl.drag.toplevel_drag) return ENOMEM;
            _glfw.wl.drag.toplevel_xdg_surface = xdg_wm_base_get_xdg_surface(_glfw.wl.wmBase, _glfw.wl.drag.drag_icon);
            if (!_glfw.wl.drag.toplevel_xdg_surface) return ENOMEM;
            xdg_surface_add_listener(_glfw.wl.drag.toplevel_xdg_surface, &drag_toplevel_xdg_surface_listener, NULL);
            _glfw.wl.drag.toplevel_xdg_toplevel = xdg_surface_get_toplevel(_glfw.wl.drag.toplevel_xdg_surface);
            if (!_glfw.wl.drag.toplevel_xdg_toplevel) return ENOMEM;
            xdg_toplevel_add_listener(_glfw.wl.drag.toplevel_xdg_toplevel, &drag_toplevel_listener, NULL);
            _glfw.wl.drag.toplevel_buffer = icon_buffer;
            icon_buffer = NULL;
            // Initial empty commit triggers the xdg_surface configure event.
            wl_surface_commit(_glfw.wl.drag.drag_icon);
        } else {
            // For non-toplevel drag: set pending buffer state but do NOT commit yet.
            // The surface gets the DND role when start_drag is called. Committing
            // before role assignment means mutter won't process the buffer through
            // the DND surface role's apply_state path.
            wl_surface_attach(_glfw.wl.drag.drag_icon, icon_buffer, 0, 0);
            wl_surface_damage(_glfw.wl.drag.drag_icon, 0, 0, INT32_MAX, INT32_MAX);
        }
    }

    // Start the drag operation. For toplevel drags the icon surface is NULL
    // since the xdg_toplevel itself serves as the visible drag representation.
    wl_data_device_start_drag(
        _glfw.wl.dataDevice,
        _glfw.wl.drag.source,
        window->wl.surface,
        _glfw.wl.drag.toplevel_drag ? NULL : _glfw.wl.drag.drag_icon,
        _glfw.wl.pointer_grab_serial);

    if (_glfw.wl.drag.toplevel_drag) {
        // Attach the toplevel AFTER start_drag, otherwise doesnt work on mutter
        xdg_toplevel_drag_v1_attach(_glfw.wl.drag.toplevel_drag, _glfw.wl.drag.toplevel_xdg_toplevel, 0, 0);
    } else if (_glfw.wl.drag.drag_icon) {
        // For non-toplevel drag: now that start_drag has assigned the DND role
        // to the icon surface, commit the pending buffer+damage state. This
        // ensures mutter's DND surface role processes the buffer.
        wl_surface_commit(_glfw.wl.drag.drag_icon);
    }

    if (icon_buffer) wl_buffer_destroy(icon_buffer);

    // The pointer_button_count check above uses the client side view of the
    // implicit grab, which can be stale: the button may already be released
    // with the release event still in flight, in which case the compositor
    // silently ignores start_drag and the data source never receives any
    // event. Detect that with a sync: an accepted start_drag synchronously
    // produces events ordered before the sync callback.
    _glfw.wl.drag.session_confirmed = false;
    _glfw.wl.drag.sync_retries = 0;
    _glfw.wl.drag.start_confirmation = wl_display_sync(_glfw.wl.display);
    if (_glfw.wl.drag.start_confirmation) wl_callback_add_listener(_glfw.wl.drag.start_confirmation, &drag_start_confirmation_listener, NULL);

    return 0;
}
// }}}
