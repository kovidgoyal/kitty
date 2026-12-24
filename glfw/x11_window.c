//========================================================================
// GLFW 3.4 X11 - www.glfw.org
//------------------------------------------------------------------------
// Copyright (c) 2002-2006 Marcus Geelnard
// Copyright (c) 2006-2019 Camilla Löwy <elmindreda@glfw.org>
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
#include <X11/Xutil.h>
#include "math.h"
#include "backend_utils.h"
#include "linux_notify.h"
#include "linux_session_monitor.h"
#include "../kitty/monotonic.h"

#include <X11/cursorfont.h>
#include <X11/Xmd.h>

#include <string.h>
#include <stdio.h>
#include <stdlib.h>
#include <limits.h>
#include <errno.h>
#include <assert.h>

// Action for EWMH client messages
#define _NET_WM_STATE_REMOVE 0
#define _NET_WM_STATE_ADD 1
#define _NET_WM_STATE_TOGGLE 2

// X11 momentum scrolling timer state
static struct {
    unsigned long long timer_id;
    GLFWid window_id;
    GLFWScrollEvent last_event;
} x11_momentum_scroll_state = {0};

static void
x11_scroll_stop_timer_callback(unsigned long long timer_id UNUSED, void *data UNUSED) {
    x11_momentum_scroll_state.timer_id = 0;
    _GLFWwindow *w = _glfwWindowForId(x11_momentum_scroll_state.window_id);
    if (w) {
        x11_momentum_scroll_state.last_event.y_offset = 0;
        x11_momentum_scroll_state.last_event.x_offset = 0;
        x11_momentum_scroll_state.last_event.unscaled.x = 0;
        x11_momentum_scroll_state.last_event.unscaled.y = 0;
        x11_momentum_scroll_state.last_event.phase = GLFW_SCROLL_PHASE_ENDED;
        // The gesture ended when its last event happened, not when this timer
        // fired, so the end keeps the time of the last event
        glfw_handle_scroll_event_for_momentum(w, &x11_momentum_scroll_state.last_event, true, true);
    } else {
        // Window no longer exists, cancel any ongoing momentum
        glfw_cancel_momentum_scroll();
    }
}

static void
x11_cancel_momentum_scroll_timer(void) {
    if (x11_momentum_scroll_state.timer_id) {
        glfwRemoveTimer(x11_momentum_scroll_state.timer_id);
        x11_momentum_scroll_state.timer_id = 0;
    }
    x11_momentum_scroll_state.window_id = 0;
}

// XInput has no end of gesture events, so a gesture is considered to end when
// no scroll events arrive for a while. If something other than scrolling
// happens before that, the gesture is cancelled instead.
static void
x11_cancel_scroll_gesture(void) {
    if (!x11_momentum_scroll_state.timer_id) return;
    _GLFWwindow *w = _glfwWindowForId(x11_momentum_scroll_state.window_id);
    GLFWScrollEvent ev = x11_momentum_scroll_state.last_event;
    x11_cancel_momentum_scroll_timer();
    if (w) {
        ev.x_offset = 0;
        ev.y_offset = 0;
        ev.unscaled.x = 0;
        ev.unscaled.y = 0;
        ev.phase = GLFW_SCROLL_PHASE_CANCELLED;
        ev.timestamp = monotonic();
        _glfwInputScroll(w, &ev);
    }
}

// Additional mouse button names for XButtonEvent
#define Button6 6
#define Button7 7

// Motif WM hints flags
#define MWM_HINTS_DECORATIONS 2
#define MWM_DECOR_ALL 1

#define _GLFW_XDND_VERSION 5

// Wait for data to arrive using poll
// This avoids blocking other threads via the per-display Xlib lock that also
// covers GLX functions
//
static unsigned _glfwDispatchX11Events(void);

// Forward declarations for drag source helper functions
static void send_drag_data(const char *mime_type, const char *data, size_t data_sz, Window requestor, Atom property, Atom target);
static bool add_pending_request(const char *mime_type, Window requestor, Atom property, Atom target);
static void handle_drag_motion(int root_x, int root_y, Time timestamp);
static void handle_drag_button_release(Time timestamp);
static void handle_xdnd_status(const XClientMessageEvent *event);
static void handle_xdnd_finished(const XClientMessageEvent *event);
static bool create_drag_thumbnail(const GLFWimage *thumbnail, int x, int y);
static bool render_drag_thumbnail_to_pixmap(const GLFWimage *thumbnail);

// Render frames using the Present extension {{{
// A render frame is requested with a PresentNotifyMSC request for the next
// vertical blank (MSC) of the CRTC the window is on. The X server answers it
// with a PresentCompleteNotify event. These events are delivered to a special
// event queue rather than to the Xlib event queue, as Xlib cannot parse them.
// Since X servers differ in how they interpret a request for "the next MSC"
// (Xwayland completes it immediately), the current MSC is first queried with
// a request that completes immediately, and then the frame is requested for
// the MSC after it. Xwayland also completes requests for a specific MSC one
// MSC early, which is detected and compensated for.

static void
sendNotifyMSC(_GLFWwindow *window, uint64_t target_msc) {
    xcb_connection_t *conn = XGetXCBConnection(_glfw.x11.display);
    window->x11.frame.serial++;
    _glfw.x11.present.notify_msc(conn, window->x11.handle, window->x11.frame.serial, target_msc, 0, 0);
    xcb_flush(conn);
}

static void
destroyPresentEvents(_GLFWwindow *window) {
    if (!window->x11.frame.special_event) return;
    xcb_connection_t *conn = XGetXCBConnection(_glfw.x11.display);
    // Stop the X server sending events before removing the queue, so that they
    // dont end up in the Xlib event queue
    if (window->x11.handle) _glfw.x11.present.select_input(conn, window->x11.frame.eid, window->x11.handle, 0);
    xcb_unregister_for_special_event(conn, window->x11.frame.special_event);
    window->x11.frame.special_event = NULL;
    window->x11.frame.pending = false;
}

static bool
ensurePresentEvents(_GLFWwindow *window) {
    if (window->x11.frame.special_event) return true;
    if (window->x11.frame.failed || !window->x11.handle) return false;
    xcb_connection_t *conn = XGetXCBConnection(_glfw.x11.display);
    const uint32_t eid = xcb_generate_id(conn);
    // Register the queue before selecting the events so that none are missed
    xcb_special_event_t *special_event = xcb_register_for_special_xge(conn, _glfw.x11.present.id, eid, NULL);
    if (!special_event) {
        window->x11.frame.failed = true;
        _glfwInputError(GLFW_PLATFORM_ERROR, "X11: Failed to register for Present events");
        return false;
    }
    xcb_generic_error_t *err =
        xcb_request_check(conn, _glfw.x11.present.select_input_checked(conn, eid, window->x11.handle, GLFW_XCB_PRESENT_EVENT_MASK_COMPLETE_NOTIFY));
    if (err) {
        window->x11.frame.failed = true;
        _glfwInputError(GLFW_PLATFORM_ERROR, "X11: Failed to select Present events with error code: %d", err->error_code);
        free(err);
        xcb_unregister_for_special_event(conn, special_event);
        return false;
    }
    window->x11.frame.special_event = special_event;
    window->x11.frame.eid = eid;
    return true;
}

// Estimate the frame period from consecutive frames. Frames separated by a
// period of inactivity can give wildly wrong estimates, as some X servers,
// such as Xwayland, dont increment the MSC when the window is idle, so
// implausible values are discarded and the median of recent estimates is used.
static void
recordFramePeriod(_GLFWwindow *window, uint64_t msc, uint64_t ust) {
    if (window->x11.frame.last_msc && msc > window->x11.frame.last_msc && ust > window->x11.frame.last_ust) {
        const monotonic_t period = (monotonic_t)((ust - window->x11.frame.last_ust) * 1000ull / (msc - window->x11.frame.last_msc));
        if (period >= ms_to_monotonic_t(1ll) && period <= ms_to_monotonic_t(50ll)) {
            const unsigned n = arraysz(window->x11.frame.period_samples);
            window->x11.frame.period_samples[window->x11.frame.next_period_sample] = period;
            window->x11.frame.next_period_sample = (window->x11.frame.next_period_sample + 1) % n;
            if (window->x11.frame.num_period_samples < n) window->x11.frame.num_period_samples++;
        }
    }
    window->x11.frame.last_msc = msc;
    window->x11.frame.last_ust = ust;
}

static int
compareMonotonic(const void *a, const void *b) {
    const monotonic_t x = *(const monotonic_t *)a, y = *(const monotonic_t *)b;
    return (x > y) - (x < y);
}

// Dispatch render frames to the callbacks. Must be called whenever data could
// have been read from the X connection, as that is when events are moved to
// the special event queues, after which the X connection does not poll ready.
static unsigned
dispatchPresentEvents(void) {
    if (!_glfw.x11.present.available) return 0;
    unsigned dispatched = 0;
    xcb_connection_t *conn = XGetXCBConnection(_glfw.x11.display);
    for (_GLFWwindow *window = _glfw.windowListHead; window; window = window->next) {
        if (!window->x11.frame.special_event) continue;
        bool frame_ready = false;
        xcb_generic_event_t *ev;
        while ((ev = xcb_poll_for_special_event(conn, window->x11.frame.special_event)) != NULL) {
            const GLFWXcbPresentCompleteNotifyEvent *ce = (const GLFWXcbPresentCompleteNotifyEvent *)ev;
            // The events for buffers presented to the window by the GPU driver
            // are also received and are ignored, as are responses to superseded
            // requests, since the response to the latest request arrives at the
            // same or the next vertical blank
            if (ce->event_type == GLFW_XCB_PRESENT_COMPLETE_NOTIFY && ce->kind == GLFW_XCB_PRESENT_COMPLETE_KIND_NOTIFY_MSC &&
                ce->serial == window->x11.frame.serial && window->x11.frame.pending) {
                if (window->x11.frame.querying) {
                    window->x11.frame.querying = false;
                    window->x11.frame.query_msc = ce->msc;
                    sendNotifyMSC(window, ce->msc + 1 + _glfw.x11.present.extra_target_msc);
                } else if (ce->msc > window->x11.frame.query_msc) {
                    window->x11.frame.pending = false;
                    frame_ready = true;
                    recordFramePeriod(window, ce->msc, ce->ust);
                } else {
                    // Completed before the MSC changed, so the X server completes
                    // requests early, compensate for it. Limit the compensation
                    // so that a broken server cannot cause a request storm.
                    if (_glfw.x11.present.extra_target_msc < 2) {
                        _glfw.x11.present.extra_target_msc++;
                        debug_rendering(
                            "X server completes PresentNotifyMSC early, requesting %llu extra MSC(s)\n",
                            (unsigned long long)_glfw.x11.present.extra_target_msc);
                    }
                    sendNotifyMSC(window, window->x11.frame.query_msc + 1 + _glfw.x11.present.extra_target_msc);
                }
            }
            free(ev);
        }
        if (frame_ready && window->x11.frame.callback) {
            dispatched++;
            window->x11.frame.callback(window->x11.frame.id);
        }
    }
    return dispatched;
}
// }}}

static void
handleEvents(monotonic_t timeout) {
    EVDBG("starting handleEvents(%.2f)", monotonic_t_to_s_double(timeout));
    int display_read_ok = pollForEvents(&_glfw.x11.eventLoopData, timeout, NULL);
    EVDBG("display_read_ok: %d", display_read_ok);
    if (display_read_ok) {
        unsigned dispatched = _glfwDispatchX11Events();
        (void)dispatched;
        EVDBG("dispatched %u X11 events", dispatched);
    }
    glfw_ibus_dispatch(&_glfw.x11.xkb.ibus);
    glfw_dbus_session_bus_dispatch();
    EVDBG("other dispatch done");
    if (_glfw.x11.eventLoopData.wakeup_fd_ready) check_for_wakeup_events(&_glfw.x11.eventLoopData);
}

static bool
waitForX11Event(monotonic_t timeout) {
    // returns true if there is X11 data waiting to be read, does not run watches and timers
    monotonic_t end_time = glfwGetTime() + timeout;
    while (true) {
        if (timeout >= 0) {
            const int result = pollWithTimeout(_glfw.x11.eventLoopData.fds, 1, timeout);
            if (result > 0) return true;
            timeout = end_time - glfwGetTime();
            if (timeout <= 0) return false;
            if (result < 0 && (errno == EINTR || errno == EAGAIN)) continue;
            return false;
        } else {
            const int result = poll(_glfw.x11.eventLoopData.fds, 1, -1);
            if (result > 0) return true;
            if (result < 0 && (errno == EINTR || errno == EAGAIN)) continue;
            return false;
        }
    }
}

// Waits until a VisibilityNotify event arrives for the specified window or the
// timeout period elapses (ICCCM section 4.2.2)
//
static bool
waitForVisibilityNotify(_GLFWwindow *window) {
    const monotonic_t deadline = glfwGetTime() + ms_to_monotonic_t(100ll);
    XEvent dummy;

    while (!XCheckTypedWindowEvent(_glfw.x11.display, window->x11.handle, VisibilityNotify, &dummy)) {
        const monotonic_t now = glfwGetTime();
        if (now >= deadline || !waitForX11Event(deadline - now)) return false;
    }

    return true;
}

// Returns whether the window is iconified
//
static int
getWindowState(_GLFWwindow *window) {
    int result = WithdrawnState;
    struct {
        CARD32 state;
        Window icon;
    } *state = NULL;

    if (_glfwGetWindowPropertyX11(window->x11.handle, _glfw.x11.WM_STATE, _glfw.x11.WM_STATE, (unsigned char **)&state) >= 2) { result = state->state; }

    if (state) XFree(state);

    return result;
}

// Returns whether the event is a selection event
//
static Bool
isSelectionEvent(Display *display UNUSED, XEvent *event, XPointer pointer UNUSED) {
    if (event->xany.window != _glfw.x11.helperWindowHandle) return False;

    return event->type == SelectionRequest || event->type == SelectionNotify || event->type == SelectionClear;
}

// Returns whether it is a _NET_FRAME_EXTENTS event for the specified window
//
static Bool
isFrameExtentsEvent(Display *display UNUSED, XEvent *event, XPointer pointer) {
    _GLFWwindow *window = (_GLFWwindow *)pointer;
    return event->type == PropertyNotify && event->xproperty.state == PropertyNewValue && event->xproperty.window == window->x11.handle &&
           event->xproperty.atom == _glfw.x11.NET_FRAME_EXTENTS;
}

// Returns whether it is a property event for the specified selection transfer
//
static Bool
isSelPropNewValueNotify(Display *display UNUSED, XEvent *event, XPointer pointer) {
    XEvent *notification = (XEvent *)pointer;
    return event->type == PropertyNotify && event->xproperty.state == PropertyNewValue && event->xproperty.window == notification->xselection.requestor &&
           event->xproperty.atom == notification->xselection.property;
}

// Translates an X event modifier state mask
//
static int
translateState(int state) {
    int mods = 0;

    /* Need some way to expose hyper and meta without xkbcommon-x11 */
    if (state & ShiftMask) mods |= GLFW_MOD_SHIFT;
    if (state & ControlMask) mods |= GLFW_MOD_CONTROL;
    if (state & Mod1Mask) mods |= GLFW_MOD_ALT;
    if (state & Mod4Mask) mods |= GLFW_MOD_SUPER;
    if (state & LockMask) mods |= GLFW_MOD_CAPS_LOCK;
    if (state & Mod2Mask) mods |= GLFW_MOD_NUM_LOCK;

    // Only button/DND events reach here; key events get their modifiers from the
    // xkb state, which is remapped in glfw_xkb_update_modifiers(). Remap here too
    // so mouse_map and map agree on X11.
    return _glfwApplyModifierRemap(mods);
}

// Sends an EWMH or ICCCM event to the window manager
//
static void
sendEventToWM(_GLFWwindow *window, Atom type, long a, long b, long c, long d, long e) {
    XEvent event = {ClientMessage};
    event.xclient.window = window->x11.handle;
    event.xclient.format = 32; // Data is 32-bit longs
    event.xclient.message_type = type;
    event.xclient.data.l[0] = a;
    event.xclient.data.l[1] = b;
    event.xclient.data.l[2] = c;
    event.xclient.data.l[3] = d;
    event.xclient.data.l[4] = e;

    XSendEvent(_glfw.x11.display, _glfw.x11.root, False, SubstructureNotifyMask | SubstructureRedirectMask, &event);
}

// Updates the normal hints according to the window settings
//
static void
updateNormalHints(_GLFWwindow *window, int width, int height) {
    XSizeHints *hints = XAllocSizeHints();

    if (!window->monitor) {
        if (window->resizable) {
            if (window->minwidth != GLFW_DONT_CARE && window->minheight != GLFW_DONT_CARE) {
                hints->flags |= PMinSize;
                hints->min_width = window->minwidth;
                hints->min_height = window->minheight;
            }

            if (window->maxwidth != GLFW_DONT_CARE && window->maxheight != GLFW_DONT_CARE) {
                hints->flags |= PMaxSize;
                hints->max_width = window->maxwidth;
                hints->max_height = window->maxheight;
            }

            if (window->numer != GLFW_DONT_CARE && window->denom != GLFW_DONT_CARE) {
                hints->flags |= PAspect;
                hints->min_aspect.x = hints->max_aspect.x = window->numer;
                hints->min_aspect.y = hints->max_aspect.y = window->denom;
            }

            if (window->widthincr != GLFW_DONT_CARE && window->heightincr != GLFW_DONT_CARE && !window->x11.maximized) {
                hints->flags |= PResizeInc;
                hints->width_inc = window->widthincr;
                hints->height_inc = window->heightincr;
            }
        } else {
            hints->flags |= (PMinSize | PMaxSize);
            hints->min_width = hints->max_width = width;
            hints->min_height = hints->max_height = height;
        }
    }

    hints->flags |= PWinGravity;
    hints->win_gravity = StaticGravity;

    XSetWMNormalHints(_glfw.x11.display, window->x11.handle, hints);
    XFree(hints);
}

static bool
is_window_fullscreen(_GLFWwindow *window) {
    Atom *states;
    unsigned long i;
    bool ans = false;
    if (!_glfw.x11.NET_WM_STATE || !_glfw.x11.NET_WM_STATE_FULLSCREEN) return ans;
    const unsigned long count = _glfwGetWindowPropertyX11(window->x11.handle, _glfw.x11.NET_WM_STATE, XA_ATOM, (unsigned char **)&states);

    for (i = 0; i < count; i++) {
        if (states[i] == _glfw.x11.NET_WM_STATE_FULLSCREEN) {
            ans = true;
            break;
        }
    }

    if (states) XFree(states);

    return ans;
}

static void
set_fullscreen(_GLFWwindow *window, bool on) {
    if (_glfw.x11.NET_WM_STATE && _glfw.x11.NET_WM_STATE_FULLSCREEN) {
        sendEventToWM(window, _glfw.x11.NET_WM_STATE, on ? _NET_WM_STATE_ADD : _NET_WM_STATE_REMOVE, _glfw.x11.NET_WM_STATE_FULLSCREEN, 0, 1, 0);
        // Enable compositor bypass
        if (!window->x11.transparent) {
            if (on) {
                const unsigned long value = 1;

                XChangeProperty(
                    _glfw.x11.display, window->x11.handle, _glfw.x11.NET_WM_BYPASS_COMPOSITOR, XA_CARDINAL, 32, PropModeReplace, (unsigned char *)&value, 1);
            } else {
                XDeleteProperty(_glfw.x11.display, window->x11.handle, _glfw.x11.NET_WM_BYPASS_COMPOSITOR);
            }
        }

    } else {
        static bool warned = false;
        if (!warned) {
            warned = true;
            _glfwInputError(GLFW_PLATFORM_ERROR, "X11: Failed to toggle fullscreen, the window manager does not support it");
        }
    }
}

bool
_glfwPlatformIsFullscreen(_GLFWwindow *window, unsigned int flags UNUSED) {
    return is_window_fullscreen(window);
}

bool
_glfwPlatformToggleFullscreen(_GLFWwindow *window, unsigned int flags UNUSED) {
    bool already_fullscreen = is_window_fullscreen(window);
    set_fullscreen(window, !already_fullscreen);
    return !already_fullscreen;
}

// Updates the full screen status of the window
//
static void
updateWindowMode(_GLFWwindow *window) {
    if (window->monitor) {
        if (_glfw.x11.xinerama.available && _glfw.x11.NET_WM_FULLSCREEN_MONITORS) {
            sendEventToWM(
                window,
                _glfw.x11.NET_WM_FULLSCREEN_MONITORS,
                window->monitor->x11.index,
                window->monitor->x11.index,
                window->monitor->x11.index,
                window->monitor->x11.index,
                0);
        }

        set_fullscreen(window, true);

    } else {
        if (_glfw.x11.xinerama.available && _glfw.x11.NET_WM_FULLSCREEN_MONITORS) {
            XDeleteProperty(_glfw.x11.display, window->x11.handle, _glfw.x11.NET_WM_FULLSCREEN_MONITORS);
        }

        set_fullscreen(window, false);
    }
}


// Encode a Unicode code point to a UTF-8 stream
// Based on cutef8 by Jeff Bezanson (Public Domain)
//
static size_t
encodeUTF8(char *s, unsigned int ch) {
    size_t count = 0;

    if (ch < 0x80) s[count++] = (char)ch;
    else if (ch < 0x800) {
        s[count++] = (ch >> 6) | 0xc0;
        s[count++] = (ch & 0x3f) | 0x80;
    } else if (ch < 0x10000) {
        s[count++] = (ch >> 12) | 0xe0;
        s[count++] = ((ch >> 6) & 0x3f) | 0x80;
        s[count++] = (ch & 0x3f) | 0x80;
    } else if (ch < 0x110000) {
        s[count++] = (ch >> 18) | 0xf0;
        s[count++] = ((ch >> 12) & 0x3f) | 0x80;
        s[count++] = ((ch >> 6) & 0x3f) | 0x80;
        s[count++] = (ch & 0x3f) | 0x80;
    }

    return count;
}

// Convert the specified Latin-1 string to UTF-8
//
static char *
convertLatin1toUTF8(const char *source) {
    size_t size = 1;
    const char *sp;

    if (source) {
        for (sp = source; *sp; sp++) size += (*sp & 0x80) ? 2 : 1;
    }

    char *target = calloc(size, 1);
    char *tp = target;

    if (source) {
        for (sp = source; *sp; sp++) tp += encodeUTF8(tp, *sp);
    }

    return target;
}

// Updates the cursor image according to its cursor mode
//
static void
updateCursorImage(_GLFWwindow *window) {
    if (window->cursorMode == GLFW_CURSOR_NORMAL) {
        if (window->cursor) {
            XDefineCursor(_glfw.x11.display, window->x11.handle, window->cursor->x11.handle);
        } else XUndefineCursor(_glfw.x11.display, window->x11.handle);
    } else {
        XDefineCursor(_glfw.x11.display, window->x11.handle, _glfw.x11.hiddenCursorHandle);
    }
}

// Enable XI2 raw mouse motion events
//
static void
enableRawMouseMotion(_GLFWwindow *window UNUSED) {
    XIEventMask em;
    unsigned char mask[XIMaskLen(XI_RawMotion)] = {0};

    em.deviceid = XIAllMasterDevices;
    em.mask_len = sizeof(mask);
    em.mask = mask;
    XISetMask(mask, XI_RawMotion);

    XISelectEvents(_glfw.x11.display, _glfw.x11.root, &em, 1);
}

// Disable XI2 raw mouse motion events
//
static void
disableRawMouseMotion(_GLFWwindow *window UNUSED) {
    XIEventMask em;
    unsigned char mask[] = {0};

    em.deviceid = XIAllMasterDevices;
    em.mask_len = sizeof(mask);
    em.mask = mask;

    XISelectEvents(_glfw.x11.display, _glfw.x11.root, &em, 1);
}

// Select XI2 smooth scrolling events on a window if there are scroll devices,
// otherwise deselect them
//
static void
updateSmoothScrolling(_GLFWwindow *window) {
    if (!_glfw.x11.xi.available) return;
    // Select XI_Motion events on the window
    XIEventMask em;
    unsigned char mask[XIMaskLen(XI_Motion)] = {0};

    em.deviceid = XIAllDevices;
    em.mask_len = sizeof(mask);
    em.mask = mask;
    if (_glfw.x11.xi.num_scroll_devices) XISetMask(mask, XI_Motion);

    XISelectEvents(_glfw.x11.display, window->x11.handle, &em, 1);
}

// Return true if the core wheel button event was emulated by the X server from
// smooth scroll valuators that have already been handled via XI_Motion
//
static bool
isEmulatedScrollButton(const XButtonEvent *event) {
    return _glfw.x11.xi.num_scroll_devices && _glfw.x11.xi.last_smooth_scroll_time != CurrentTime && event->time == _glfw.x11.xi.last_smooth_scroll_time;
}

static void
resetScrollValuators(void) {
    for (unsigned i = 0; i < _glfw.x11.xi.num_scroll_devices; i++) {
        XIScrollDevice *d = &_glfw.x11.xi.scroll_devices[i];
        for (unsigned k = 0; k < d->num_valuators; k++) d->valuators[k].initialized = false;
    }
}

// Apply disabled cursor mode to a focused window
//
static void
disableCursor(_GLFWwindow *window) {
    if (window->rawMouseMotion) enableRawMouseMotion(window);

    _glfw.x11.disabledCursorWindow = window;
    _glfwPlatformGetCursorPos(window, &_glfw.x11.restoreCursorPosX, &_glfw.x11.restoreCursorPosY);
    updateCursorImage(window);
    _glfwCenterCursorInContentArea(window);
    XGrabPointer(
        _glfw.x11.display,
        window->x11.handle,
        True,
        ButtonPressMask | ButtonReleaseMask | PointerMotionMask,
        GrabModeAsync,
        GrabModeAsync,
        window->x11.handle,
        _glfw.x11.hiddenCursorHandle,
        CurrentTime);
}

// Exit disabled cursor mode for the specified window
//
static void
enableCursor(_GLFWwindow *window) {
    if (window->rawMouseMotion) disableRawMouseMotion(window);

    _glfw.x11.disabledCursorWindow = NULL;
    XUngrabPointer(_glfw.x11.display, CurrentTime);
    _glfwPlatformSetCursorPos(window, _glfw.x11.restoreCursorPosX, _glfw.x11.restoreCursorPosY);
    updateCursorImage(window);
}

typedef unsigned long strut_type;

typedef struct WindowGeometry {
    int x, y, width, height;
    bool needs_strut;
    strut_type struts[12];
} WindowGeometry;

#define config (window->x11.layer_shell.config)

static _GLFWmonitor *
find_monitor_by_name(const char *name) {
    if (!name || !name[0]) return (_GLFWmonitor *)glfwGetPrimaryMonitor();
    ;
    for (int i = 0; i < _glfw.monitorCount; i++) {
        _GLFWmonitor *m = _glfw.monitors[i];
        if (strcmp(m->name, name) == 0) return m;
    }
    return (_GLFWmonitor *)glfwGetPrimaryMonitor();
    ;
}


static WindowGeometry
calculate_layer_geometry(_GLFWwindow *window) {
    _GLFWmonitor *monitor = find_monitor_by_name(config.output_name);
    MonitorGeometry mg = _glfwPlatformGetMonitorGeometry((_GLFWmonitor *)glfwGetPrimaryMonitor());
    WindowGeometry ans = {0};
    debug_rendering(
        "Monitor: %s full: %dx%d@%dx%d workarea: %dx%d@%dx%d\n",
        monitor->name,
        mg.full.width,
        mg.full.height,
        mg.full.x,
        mg.full.y,
        mg.workarea.width,
        mg.workarea.height,
        mg.workarea.x,
        mg.workarea.y);
    ans.width = mg.full.width;
    ans.height = mg.full.height;
    ans.x = mg.full.x;
    ans.y = mg.full.y;
    ans.needs_strut = config.type == GLFW_LAYER_SHELL_PANEL;
    if (config.type == GLFW_LAYER_SHELL_BACKGROUND) {
        ans.x += config.requested_left_margin;
        ans.y += config.requested_top_margin;
        ans.width -= config.requested_left_margin + config.requested_right_margin;
        ans.height -= config.requested_top_margin + config.requested_bottom_margin;
        return ans;
    }
    float xscale = (float)config.expected.xscale, yscale = (float)config.expected.yscale;
    _glfwPlatformGetWindowContentScale(window, &xscale, &yscale);
    unsigned cell_width, cell_height;
    double left_edge_spacing, top_edge_spacing, right_edge_spacing, bottom_edge_spacing;
    config.size_callback(
        (GLFWwindow *)window, xscale, yscale, &cell_width, &cell_height, &left_edge_spacing, &top_edge_spacing, &right_edge_spacing, &bottom_edge_spacing);
    double spacing_x = left_edge_spacing + right_edge_spacing;
    double spacing_y = top_edge_spacing + bottom_edge_spacing;
    double xsz = config.x_size_in_pixels ? (unsigned)(config.x_size_in_pixels * xscale) : (cell_width * config.x_size_in_cells);
    double ysz = config.y_size_in_pixels ? (unsigned)(config.y_size_in_pixels * yscale) : (cell_height * config.y_size_in_cells);
    ans.width = (int)(1. + spacing_x + xsz);
    ans.height = (int)(1. + spacing_y + ysz);
    GeometryRect m = config.type == GLFW_LAYER_SHELL_TOP || config.type == GLFW_LAYER_SHELL_OVERLAY ? mg.workarea : mg.full;
    static const struct {
        unsigned left, right, top, bottom, left_start_y, left_end_y, right_start_y, right_end_y, top_start_x, top_end_x, bottom_start_x, bottom_end_x;
    } s = {0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11};

    switch (config.edge) {
        case GLFW_EDGE_LEFT:
            ans.x = m.x + config.requested_left_margin;
            ans.y = m.y + config.requested_top_margin;
            ans.height = m.height - config.requested_bottom_margin - config.requested_top_margin;
            ans.struts[s.left] = ans.width;
            ans.struts[s.left_end_y] = ans.height;
            break;
        case GLFW_EDGE_RIGHT:
            ans.x = m.x + m.width - config.requested_right_margin - ans.width;
            ans.y = m.y + config.requested_top_margin;
            ans.height = m.height - config.requested_bottom_margin - config.requested_top_margin;
            ans.struts[s.right] = ans.width;
            ans.struts[s.right_end_y] = ans.height;
            break;
        case GLFW_EDGE_TOP:
            ans.x = m.x + config.requested_left_margin;
            ans.y = m.y + config.requested_top_margin;
            ans.width = m.width - config.requested_right_margin - config.requested_left_margin;
            ans.struts[s.top] = ans.height;
            ans.struts[s.top_end_x] = ans.width;
            break;
        case GLFW_EDGE_BOTTOM:
            ans.x = m.x + config.requested_left_margin;
            ans.y = m.height - config.requested_bottom_margin - ans.height;
            ans.width = m.width - config.requested_right_margin - config.requested_left_margin;
            ans.struts[s.bottom] = ans.height;
            ans.struts[s.bottom_end_x] = ans.width;
            break;
        case GLFW_EDGE_NONE:
            ans.needs_strut = false;
            ans.x = m.x + config.requested_left_margin;
            ans.y = m.y + config.requested_top_margin;
            break;
        case GLFW_EDGE_CENTER_SIZED:
            ans.needs_strut = false;
            ans.x = (m.width - ans.width) / 2;
            ans.y = (m.height - ans.height) / 2;
            break;
        default:
            ans.needs_strut = false;
            ans.x = m.x + config.requested_left_margin;
            ans.y = m.y + config.requested_top_margin;
            ans.height = m.height - config.requested_bottom_margin - config.requested_top_margin;
            ans.width = m.width - config.requested_right_margin - config.requested_left_margin;
            break;
    }
    debug_rendering(
        "Calculating layer geometry at scale: %f cell size: (%u, %u) -> %dx%d@%dx%d needs_strut: %d\n",
        xscale,
        cell_width,
        cell_height,
        ans.width,
        ans.height,
        ans.x,
        ans.y,
        ans.needs_strut) return ans;
}

GLFWAPI bool
glfwIsLayerShellSupported(void) {
    return _glfw.x11.NET_WM_WINDOW_TYPE != 0 && _glfw.x11.NET_WM_STATE != 0;
}


static bool
update_wm_hints(_GLFWwindow *window, const WindowGeometry *wg, const _GLFWwndconfig *wndconfig) {
    XWMHints *hints = XAllocWMHints();
    bool is_layer_shell = window->x11.layer_shell.is_active;
    bool ok = false;
    if (hints) {
        ok = true;
        hints->flags = StateHint | InputHint;
        hints->initial_state = NormalState;
        hints->input = true;
        if (is_layer_shell && config.focus_policy == GLFW_FOCUS_NOT_ALLOWED) hints->input = false;
        XSetWMHints(_glfw.x11.display, window->x11.handle, hints);
        XFree(hints);
    } else _glfwInputError(GLFW_OUT_OF_MEMORY, "X11: Failed to allocate WM hints");
    if (_glfw.x11.NET_WM_WINDOW_TYPE) {
        Atom type = 0;
        if (is_layer_shell) {
            const char *name = NULL;
#define S(which)            \
    type = _glfw.x11.which; \
    name = #which
            switch (config.type) {
                case GLFW_LAYER_SHELL_BACKGROUND: S(NET_WM_WINDOW_TYPE_DESKTOP); break;
                case GLFW_LAYER_SHELL_PANEL: S(NET_WM_WINDOW_TYPE_DOCK); break;
                default: S(NET_WM_WINDOW_TYPE_NORMAL); break;
            }
#undef S
            if (!type) {
                _glfwInputError(GLFW_PLATFORM_ERROR, "X11: Window manager does not support _%s", name);
                ok = false;
            }
        } else if (_glfw.x11.NET_WM_WINDOW_TYPE_NORMAL) type = _glfw.x11.NET_WM_WINDOW_TYPE_NORMAL;
        if (type) XChangeProperty(_glfw.x11.display, window->x11.handle, _glfw.x11.NET_WM_WINDOW_TYPE, XA_ATOM, 32, PropModeReplace, (unsigned char *)&type, 1);
    } else if (is_layer_shell) {
        _glfwInputError(GLFW_PLATFORM_ERROR, "X11: Window manager does not support _NET_WM_WINDOW_TYPE");
        ok = false;
    }
    if (is_layer_shell) {
        if (_glfw.x11.NET_WM_STRUT_PARTIAL) {
            XChangeProperty(
                _glfw.x11.display,
                window->x11.handle,
                _glfw.x11.NET_WM_STRUT_PARTIAL,
                XA_CARDINAL,
                32,
                PropModeReplace,
                (unsigned char *)(wg->needs_strut ? wg->struts : (strut_type[12]){0}),
                12);
        } else if (wg->needs_strut) {
            _glfwInputError(GLFW_PLATFORM_ERROR, "X11: Window manager does not support _NET_WM_STRUT_PARTIAL");
            ok = false;
        }
    }
    if (ok) {
        updateNormalHints(window, wg->width, wg->height);
        Atom states[8];
        unsigned count = 0;
        if (is_layer_shell) {
            _glfwPlatformSetWindowDecorated(window, false);
            if (_glfw.x11.NET_WM_STATE_STICKY) states[count++] = _glfw.x11.NET_WM_STATE_STICKY;
            if (_glfw.x11.NET_WM_STATE_SKIP_PAGER) states[count++] = _glfw.x11.NET_WM_STATE_SKIP_PAGER;
            if (_glfw.x11.NET_WM_STATE_SKIP_TASKBAR) states[count++] = _glfw.x11.NET_WM_STATE_SKIP_TASKBAR;
#define S(x)                                                                                  \
    if (_glfw.x11.x) {                                                                        \
        states[count++] = _glfw.x11.x;                                                        \
    } else {                                                                                  \
        _glfwInputError(GLFW_PLATFORM_ERROR, "X11: Window manager does not support _%s", #x); \
        ok = false;                                                                           \
    }
            switch (config.type) {
                case GLFW_LAYER_SHELL_NONE: break;
                case GLFW_LAYER_SHELL_BACKGROUND: S(NET_WM_STATE_BELOW); break;
                case GLFW_LAYER_SHELL_PANEL:
                    // i3 does not support NET_WM_STATE_BELOW but panels work without it
                    if (_glfw.x11.NET_WM_STATE_BELOW) { S(NET_WM_STATE_BELOW); }
                    break;
                case GLFW_LAYER_SHELL_TOP:
                case GLFW_LAYER_SHELL_OVERLAY: S(NET_WM_STATE_ABOVE); break;
            }
#undef S
        } else if (wndconfig) {
            if (!wndconfig->decorated) _glfwPlatformSetWindowDecorated(window, false);
            if (_glfw.x11.NET_WM_STATE && !window->monitor) {
                if (wndconfig->floating) {
                    if (_glfw.x11.NET_WM_STATE_ABOVE) states[count++] = _glfw.x11.NET_WM_STATE_ABOVE;
                }
                if (wndconfig->maximized) {
                    if (_glfw.x11.NET_WM_STATE_MAXIMIZED_VERT && _glfw.x11.NET_WM_STATE_MAXIMIZED_HORZ) {
                        states[count++] = _glfw.x11.NET_WM_STATE_MAXIMIZED_VERT;
                        states[count++] = _glfw.x11.NET_WM_STATE_MAXIMIZED_HORZ;
                        window->x11.maximized = true;
                    }
                }
            }
        }
        if (count && _glfw.x11.NET_WM_STATE)
            XChangeProperty(_glfw.x11.display, window->x11.handle, _glfw.x11.NET_WM_STATE, XA_ATOM, 32, PropModeReplace, (unsigned char *)states, count);
    }
    if (!wndconfig && ok) {
        _glfwPlatformSetWindowPos(window, wg->x, wg->y);
        _glfwPlatformSetWindowSize(window, wg->width, wg->height);
    }
    return ok;
#undef config
}

// Create the X11 window (and its colormap)
//
static bool
createNativeWindow(_GLFWwindow *window, const _GLFWwndconfig *wndconfig, Visual *visual, int depth) {
    WindowGeometry wg = {.width = wndconfig->width, .height = wndconfig->height};
    if (window->x11.layer_shell.is_active) {
        wg = calculate_layer_geometry(window);
        window->resizable = false;
    }

    // Create a colormap based on the visual used by the current context
    window->x11.colormap = XCreateColormap(_glfw.x11.display, _glfw.x11.root, visual, AllocNone);

    window->x11.transparent = _glfwIsVisualTransparentX11(visual);

    XSetWindowAttributes wa = {0};
    wa.colormap = window->x11.colormap;
    wa.event_mask = StructureNotifyMask | KeyPressMask | KeyReleaseMask | PointerMotionMask | ButtonPressMask | ButtonReleaseMask | ExposureMask |
                    FocusChangeMask | VisibilityChangeMask | EnterWindowMask | LeaveWindowMask | PropertyChangeMask;

    _glfwPushErrorTrapX11();

    window->x11.parent = _glfw.x11.root;
    debug_rendering("Creating window with geometry: %dx%d@%dx%d\n", wg.width, wg.height, wg.x, wg.y);
    window->x11.handle = XCreateWindow(
        _glfw.x11.display,
        _glfw.x11.root,
        wg.x,
        wg.y, // Position
        wg.width,
        wg.height,
        0,     // Border width
        depth, // Color depth
        InputOutput,
        visual,
        CWBorderPixel | CWColormap | CWEventMask,
        &wa);

    const int x_error = _glfwPopErrorTrapX11();

    if (!window->x11.handle || x_error != Success) {
        _glfwInputErrorX11(GLFW_PLATFORM_ERROR, x_error, "X11: Failed to create window");
        return false;
    }

    XSaveContext(_glfw.x11.display, window->x11.handle, _glfw.x11.context, (XPointer)window);

    // Declare the WM protocols supported by GLFW
    {
        Atom protocols[] = {_glfw.x11.WM_DELETE_WINDOW, _glfw.x11.NET_WM_PING};

        XSetWMProtocols(_glfw.x11.display, window->x11.handle, protocols, sizeof(protocols) / sizeof(Atom));
    }

    // Declare our PID
    {
        const long pid = getpid();

        XChangeProperty(_glfw.x11.display, window->x11.handle, _glfw.x11.NET_WM_PID, XA_CARDINAL, 32, PropModeReplace, (unsigned char *)&pid, 1);
    }

    if (!update_wm_hints(window, &wg, wndconfig)) return false;
    // without this floating window position is incorrect on KDE
    if (window->x11.layer_shell.is_active) _glfwPlatformSetWindowPos(window, wg.x, wg.y);

    // Set ICCCM WM_CLASS property
    {
        XClassHint *hint = XAllocClassHint();

        if (strlen(wndconfig->x11.instanceName) && strlen(wndconfig->x11.className)) {
            hint->res_name = (char *)wndconfig->x11.instanceName;
            hint->res_class = (char *)wndconfig->x11.className;
        } else {
            const char *resourceName = getenv("RESOURCE_NAME");
            if (resourceName && strlen(resourceName)) hint->res_name = (char *)resourceName;
            else if (strlen(wndconfig->title)) hint->res_name = (char *)wndconfig->title;
            else hint->res_name = (char *)"glfw-application";

            if (strlen(wndconfig->title)) hint->res_class = (char *)wndconfig->title;
            else hint->res_class = (char *)"GLFW-Application";
        }

        XSetClassHint(_glfw.x11.display, window->x11.handle, hint);
        XFree(hint);
    }

    // Announce support for Xdnd (drag and drop)
    {
        const Atom version = _GLFW_XDND_VERSION;
        XChangeProperty(_glfw.x11.display, window->x11.handle, _glfw.x11.XdndAware, XA_ATOM, 32, PropModeReplace, (unsigned char *)&version, 1);
    }

    _glfwPlatformSetWindowTitle(window, wndconfig->title);
    _glfwPlatformGetWindowPos(window, &window->x11.xpos, &window->x11.ypos);
    _glfwPlatformGetWindowSize(window, &window->x11.width, &window->x11.height);

    if (_glfw.hints.window.blur_radius > 0) _glfwPlatformSetWindowBlur(window, _glfw.hints.window.blur_radius);

    // Enable XI2 smooth scrolling if available
    updateSmoothScrolling(window);

    return true;
}

static size_t
get_clipboard_data(const _GLFWClipboardData *cd, const char *mime, char **data) {
    *data = NULL;
    if (cd->get_data == NULL) { return 0; }
    GLFWDataChunk chunk = cd->get_data(mime, NULL, cd->ctype);
    char *buf = NULL;
    size_t sz = 0, cap = 0;
    void *iter = chunk.iter;
    if (!iter) return 0;
    while (true) {
        chunk = cd->get_data(mime, iter, cd->ctype);
        if (!chunk.sz) break;
        if (cap < sz + chunk.sz) {
            cap = MAX(cap * 2, sz + 4 * chunk.sz);
            char *new_buf = realloc(buf, cap * sizeof(buf[0]));
            if (!new_buf) {
                free(buf);
                *data = NULL;
                cd->get_data(NULL, iter, cd->ctype);
                return 0;
            }
            buf = new_buf;
        }
        memcpy(buf + sz, chunk.data, chunk.sz);
        sz += chunk.sz;
        if (chunk.free) chunk.free((void *)chunk.free_data);
    }
    *data = buf;
    cd->get_data(NULL, iter, cd->ctype);
    return sz;
}

static void
get_atom_names(const Atom *atoms, int count, char **atom_names) {
    // The atoms come from other clients and may be invalid
    _glfwPushErrorTrapX11();
    const Status ok = XGetAtomNames(_glfw.x11.display, (Atom *)atoms, count, atom_names);
    if (_glfwPopErrorTrapX11() != Success || !ok) {
        for (int i = 0; i < count; i++) {
            _glfwPushErrorTrapX11();
            atom_names[i] = XGetAtomName(_glfw.x11.display, atoms[i]);
            if (_glfwPopErrorTrapX11() != Success) atom_names[i] = NULL;
        }
    }
}

// Requests targeting windows owned by other clients, such as selection
// requestors and drag and drop peers. These clients can destroy their windows
// at any time, so the resulting errors are expected and ignored. Use these
// only around the X requests themselves, not around calls into the
// application, so as not to ignore errors in unrelated requests.
static void
change_foreign_property(Window w, Atom property, Atom type, int format, const unsigned char *data, int nelements) {
    _glfwPushErrorTrapX11();
    XChangeProperty(_glfw.x11.display, w, property, type, format, PropModeReplace, data, nelements);
    _glfwPopErrorTrapIgnoredX11();
}

static void
send_foreign_event(Window w, XEvent *event) {
    _glfwPushErrorTrapX11();
    XSendEvent(_glfw.x11.display, w, False, NoEventMask, event);
    _glfwPopErrorTrapIgnoredX11();
}

// Set the specified property to the selection converted to the requested target
//
static Atom
writeTargetToProperty(const XSelectionRequestEvent *request) {
    const AtomArray *aa;
    const _GLFWClipboardData *cd;

    if (request->selection == _glfw.x11.PRIMARY) {
        aa = &_glfw.x11.primary_atoms;
        cd = &_glfw.primary;
    } else {
        aa = &_glfw.x11.clipboard_atoms;
        cd = &_glfw.clipboard;
    }

    if (request->property == None) {
        // The requester is a legacy client (ICCCM section 2.2)
        // We don't support legacy clients, so fail here
        return None;
    }

    if (request->target == _glfw.x11.TARGETS) {
        // The list of supported targets was requested

        Atom *targets = calloc(aa->sz + 2, sizeof(Atom));
        targets[0] = _glfw.x11.TARGETS;
        targets[1] = _glfw.x11.MULTIPLE;
        for (size_t i = 0; i < aa->sz; i++) targets[i + 2] = aa->array[i].atom;
        change_foreign_property(request->requestor, request->property, XA_ATOM, 32, (unsigned char *)targets, aa->sz + 2);
        free(targets);
        return request->property;
    }

    if (request->target == _glfw.x11.MULTIPLE) {
        // Multiple conversions were requested

        Atom *targets = NULL;
        size_t i, j, count;

        count = _glfwGetWindowPropertyX11(request->requestor, request->property, _glfw.x11.ATOM_PAIR, (unsigned char **)&targets);
        // Fails if the requestor has destroyed its window or set a malformed property
        if (!targets) return None;
        // The property is a list of (target, property) pairs
        count -= count % 2;

        for (i = 0; i < count; i += 2) {
            for (j = 0; j < aa->sz; j++) {
                if (targets[i] == aa->array[j].atom) break;
            }

            if (j < aa->sz) {
                char *data = NULL;
                size_t sz = get_clipboard_data(cd, aa->array[j].mime, &data);

                if (data) change_foreign_property(request->requestor, targets[i + 1], targets[i], 8, (unsigned char *)data, sz);
                free(data);
            } else targets[i + 1] = None;
        }

        change_foreign_property(request->requestor, request->property, _glfw.x11.ATOM_PAIR, 32, (unsigned char *)targets, count);

        XFree(targets);

        return request->property;
    }

    if (request->target == _glfw.x11.SAVE_TARGETS) {
        // The request is a check whether we support SAVE_TARGETS
        // It should be handled as a no-op side effect target

        change_foreign_property(request->requestor, request->property, _glfw.x11.NULL_, 32, NULL, 0);

        return request->property;
    }

    // Conversion to a data target was requested

    for (size_t i = 0; i < aa->sz; i++) {
        if (request->target == aa->array[i].atom) {
            // The requested target is one we support

            char *data = NULL;
            size_t sz = get_clipboard_data(cd, aa->array[i].mime, &data);
            if (data) change_foreign_property(request->requestor, request->property, request->target, 8, (unsigned char *)data, sz);
            free(data);

            return request->property;
        }
    }

    // The requested target is not supported

    return None;
}

static void
handleSelectionClear(XEvent *event) {
    if (event->xselectionclear.selection == _glfw.x11.PRIMARY) {
        _glfw_free_clipboard_data(&_glfw.primary);
        _glfwInputClipboardLost(GLFW_PRIMARY_SELECTION);
    } else {
        _glfw_free_clipboard_data(&_glfw.clipboard);
        _glfwInputClipboardLost(GLFW_CLIPBOARD);
    }
}

static void
handleSelectionRequest(XEvent *event) {
    const XSelectionRequestEvent *request = &event->xselectionrequest;

    XEvent reply = {SelectionNotify};
    reply.xselection.display = request->display;
    reply.xselection.requestor = request->requestor;
    reply.xselection.selection = request->selection;
    reply.xselection.target = request->target;
    reply.xselection.time = request->time;
    reply.xselection.property = None;

    // Handle XdndSelection (drag and drop) specially
    if (request->selection == _glfw.x11.XdndSelection && _glfw.drag.window_id) {
        // Handle TARGETS request for XdndSelection
        if (request->target == _glfw.x11.TARGETS) {
            // Return the list of supported MIME type atoms
            Atom *targets = calloc(_glfw.x11.drag.type_count + 2, sizeof(Atom));
            if (targets) {
                targets[0] = _glfw.x11.TARGETS;
                targets[1] = _glfw.x11.MULTIPLE;
                for (size_t i = 0; i < _glfw.x11.drag.type_count; i++) targets[i + 2] = _glfw.x11.drag.type_atoms[i];
                change_foreign_property(request->requestor, request->property, XA_ATOM, 32, (unsigned char *)targets, _glfw.x11.drag.type_count + 2);
                free(targets);
                reply.xselection.property = request->property;
            }
        } else {
            // Find the matching MIME type for the requested target
            const char *mime_type = NULL;
            for (size_t i = 0; i < _glfw.x11.drag.type_count; i++) {
                if (_glfw.x11.drag.type_atoms[i] == request->target) {
                    mime_type = _glfw.drag.items[i].mime_type;
                    break;
                }
            }
            if (mime_type) {
                // Check if we have preset data
                const char *data = NULL;
                size_t data_sz = 0;
                for (size_t i = 0; i < _glfw.drag.item_count; i++) {
                    if (strcmp(_glfw.drag.items[i].mime_type, mime_type) == 0) {
                        data = _glfw.drag.items[i].optional_data;
                        data_sz = _glfw.drag.items[i].data_size;
                        break;
                    }
                }

                if (data && data_sz > 0) {
                    // We have preset data, send it immediately
                    send_drag_data(mime_type, data, data_sz, request->requestor, request->property, request->target);
                    reply.xselection.property = request->property;
                } else {
                    // Add to pending requests for on-demand data
                    if (add_pending_request(mime_type, request->requestor, request->property, request->target)) {
                        // Request data from application
                        _GLFWwindow *window = _glfwWindowForId(_glfw.drag.window_id);
                        if (window) {
                            GLFWDragEvent ev = {.type = GLFW_DRAG_DATA_REQUEST, .mime_type = mime_type, .data = NULL, .data_sz = 0, .err_num = 0};
                            _glfwInputDragSourceRequest(window, &ev);

                            if (ev.data && ev.data_sz > 0) {
                                // Data provided synchronously
                                send_drag_data(mime_type, ev.data, ev.data_sz, request->requestor, request->property, request->target);
                                reply.xselection.property = request->property;
                            } else {
                                // Data will be provided asynchronously via _glfwPlatformDragDataReady
                                // Don't send SelectionNotify yet - it will be sent when data is ready
                                return;
                            }
                        }
                    }
                }
            }
        }
    } else {
        // Handle regular clipboard/primary selection
        reply.xselection.property = writeTargetToProperty(request);
    }
    send_foreign_event(request->requestor, &reply);
}

static void
getSelectionString(Atom selection, Atom *targets, size_t num_targets, GLFWclipboardwritedatafun write_data, void *object, bool report_not_found) {
#define XFREE(x)         \
    {                    \
        if (x) XFree(x); \
        x = NULL;        \
    }
    if (XGetSelectionOwner(_glfw.x11.display, selection) == _glfw.x11.helperWindowHandle) {
        write_data(object, NULL, 1);
        return;
    }
    bool found = false;
    for (size_t i = 0; !found && i < num_targets; i++) {
        char *data = NULL;
        Atom actualType = None;
        int actualFormat = 0;
        unsigned long itemCount = 0, bytesAfter = 0;
        monotonic_t start = glfwGetTime();
        XEvent notification, dummy;

        XConvertSelection(_glfw.x11.display, selection, targets[i], _glfw.x11.GLFW_SELECTION, _glfw.x11.helperWindowHandle, CurrentTime);

        while (!XCheckTypedWindowEvent(_glfw.x11.display, _glfw.x11.helperWindowHandle, SelectionNotify, &notification)) {
            monotonic_t time = glfwGetTime();
            if (time - start > s_to_monotonic_t(2ll)) return;
            waitForX11Event(s_to_monotonic_t(2ll) - (time - start));
        }

        if (notification.xselection.property == None) continue;

        XCheckIfEvent(_glfw.x11.display, &dummy, isSelPropNewValueNotify, (XPointer)&notification);

        XGetWindowProperty(
            _glfw.x11.display,
            notification.xselection.requestor,
            notification.xselection.property,
            0,
            LONG_MAX,
            True,
            AnyPropertyType,
            &actualType,
            &actualFormat,
            &itemCount,
            &bytesAfter,
            (unsigned char **)&data);

        if (actualType == _glfw.x11.INCR) {
            for (;;) {
                start = glfwGetTime();
                while (!XCheckIfEvent(_glfw.x11.display, &dummy, isSelPropNewValueNotify, (XPointer)&notification)) {
                    monotonic_t time = glfwGetTime();
                    if (time - start > s_to_monotonic_t(2ll)) { return; }
                    waitForX11Event(s_to_monotonic_t(2ll) - (time - start));
                }

                XFREE(data);
                XGetWindowProperty(
                    _glfw.x11.display,
                    notification.xselection.requestor,
                    notification.xselection.property,
                    0,
                    LONG_MAX,
                    True,
                    AnyPropertyType,
                    &actualType,
                    &actualFormat,
                    &itemCount,
                    &bytesAfter,
                    (unsigned char **)&data);

                if (itemCount) {
                    const char *string = data;
                    if (targets[i] == XA_STRING) {
                        string = convertLatin1toUTF8(data);
                        itemCount = strlen(string);
                    }
                    bool ok = write_data(object, string, itemCount);
                    if (string != data) free((void *)string);
                    if (!ok) {
                        XFREE(data);
                        break;
                    }
                } else {
                    found = true;
                    break;
                }
            }
        } else if (actualType == targets[i]) {
            if (targets[i] == XA_STRING) {
                const char *string = convertLatin1toUTF8(data);
                write_data(object, string, strlen(string));
                free((void *)string);
            } else write_data(object, data, itemCount);
            found = true;
        } else if (actualType == XA_ATOM && targets[i] == _glfw.x11.TARGETS) {
            found = true;
            write_data(object, data, sizeof(Atom) * itemCount);
        }

        XFREE(data);
    }

    if (!found && report_not_found) { _glfwInputError(GLFW_FORMAT_UNAVAILABLE, "X11: Failed to convert selection to data from clipboard"); }
#undef XFREE
}

// Make the specified window and its video mode active on its monitor
//
static void
acquireMonitor(_GLFWwindow *window) {
    if (_glfw.x11.saver.count == 0) {
        // Remember old screen saver settings
        XGetScreenSaver(_glfw.x11.display, &_glfw.x11.saver.timeout, &_glfw.x11.saver.interval, &_glfw.x11.saver.blanking, &_glfw.x11.saver.exposure);

        // Disable screen saver
        XSetScreenSaver(_glfw.x11.display, 0, 0, DontPreferBlanking, DefaultExposures);
    }

    if (!window->monitor->window) _glfw.x11.saver.count++;

    _glfwSetVideoModeX11(window->monitor, &window->videoMode);

    _glfwInputMonitorWindow(window->monitor, window);
}

// Remove the window and restore the original video mode
//
static void
releaseMonitor(_GLFWwindow *window) {
    if (window->monitor->window != window) return;

    _glfwInputMonitorWindow(window->monitor, NULL);
    _glfwRestoreVideoModeX11(window->monitor);

    _glfw.x11.saver.count--;

    if (_glfw.x11.saver.count == 0) {
        // Restore old screen saver settings
        XSetScreenSaver(_glfw.x11.display, _glfw.x11.saver.timeout, _glfw.x11.saver.interval, _glfw.x11.saver.blanking, _glfw.x11.saver.exposure);
    }
}

static void
onConfigChange(void) {
    float xscale, yscale;
    _glfwGetSystemContentScaleX11(&xscale, &yscale, true);

    if (xscale != _glfw.x11.contentScaleX || yscale != _glfw.x11.contentScaleY) {
        _GLFWwindow *window = _glfw.windowListHead;
        _glfw.x11.contentScaleX = xscale;
        _glfw.x11.contentScaleY = yscale;
        while (window) {
            _glfwInputWindowContentScale(window, xscale, yscale);
            window = window->next;
        }
    }
}

static void
handle_mouse_move_event(_GLFWwindow *window, const int x, const int y, Time time) {
    if (x != window->x11.warpCursorPosX || y != window->x11.warpCursorPosY) {
        // The cursor was moved by something other than GLFW
        if (window->cursorMode == GLFW_CURSOR_DISABLED) {
            if (_glfw.x11.disabledCursorWindow != window) return;
            if (window->rawMouseMotion) return;
            const int dx = x - window->x11.lastCursorPosX;
            const int dy = y - window->x11.lastCursorPosY;
            _glfwInputCursorPos(window, window->virtualCursorPosX + dx, window->virtualCursorPosY + dy, event_time_ms_to_monotonic((uint32_t)time));
        } else _glfwInputCursorPos(window, x, y, event_time_ms_to_monotonic((uint32_t)time));
    }
    window->x11.lastCursorPosX = x;
    window->x11.lastCursorPosY = y;
}

static bool
number_has_fractional_part(double x) {
    return fabs(x - round(x)) >= 1e-6;
}

static bool
is_multiple_of_v120_unit(double x) {
    return fabs(x * 120 - round(x * 120)) < 0.01;
}

// XWayland exposes a single pointer device for all Wayland scroll sources and
// reports deltas in units of the scroll increment. Wheel events are the
// value120 of the Wayland event divided by 120, while continuous (touchpad)
// events are the scroll distance in pixels divided by
// XWAYLAND_PIXELS_PER_SCROLL_INCREMENT. Since a wheel and a touchpad can be used
// alternately, the type has to be detected for every event, rather than once per
// device. The offsets are passed in units of the scroll increment and are
// converted to the detected type.
#define XWAYLAND_PIXELS_PER_SCROLL_INCREMENT 10.
#define XWAYLAND_HIGHRES_GESTURE_TIMEOUT_MS 100
static void
classify_xwayland_scroll(XIScrollDevice *d, double *x, double *y) {
    const monotonic_t now = monotonic();
    // Touchpad deltas can occasionally be multiples of 1/120 as well, so
    // continue treating events as high resolution while a gesture is in progress
    const bool in_highres_gesture = d->last_highres_event_at && now - d->last_highres_event_at < ms_to_monotonic_t(XWAYLAND_HIGHRES_GESTURE_TIMEOUT_MS);
    if (!in_highres_gesture && is_multiple_of_v120_unit(*x) && is_multiple_of_v120_unit(*y)) {
        d->offset_type = GLFW_SCROLL_OFFEST_V120;
        *x *= 120.;
        *y *= 120.;
    } else {
        d->offset_type = GLFW_SCROLL_OFFEST_HIGHRES;
        d->last_highres_event_at = now;
        *x *= XWAYLAND_PIXELS_PER_SCROLL_INCREMENT;
        *y *= XWAYLAND_PIXELS_PER_SCROLL_INCREMENT;
    }
    debug_input("XWayland scroll event classified as: %s\n", d->offset_type == GLFW_SCROLL_OFFEST_V120 ? "v120" : "highres");
}
#undef XWAYLAND_PIXELS_PER_SCROLL_INCREMENT
#undef XWAYLAND_HIGHRES_GESTURE_TIMEOUT_MS

static void
handle_xi_motion_event(_GLFWwindow *window, XIDeviceEvent *de) {
    XIScrollDevice *d = NULL;
    bool scroll_valuator_found = false;
    for (unsigned i = 0; i < _glfw.x11.xi.num_scroll_devices; i++) {
        XIScrollDevice *t = &_glfw.x11.xi.scroll_devices[i];
        if (t->deviceid == de->deviceid && t->sourceid == de->sourceid) {
            d = t;
            break;
        }
    }
    if (d && de->valuators.mask_len) {
        double xOffset = 0, yOffset = 0;
        // Process valuators to detect scroll events
        GLFWOffsetType type = GLFW_SCROLL_OFFEST_HIGHRES;
        unsigned vidx = 0;
        for (int i = 0; i < de->valuators.mask_len * 8; i++) {
            if (!XIMaskIsSet(de->valuators.mask, i)) continue;
            const double value = de->valuators.values[vidx++];
            XIScrollValuator *v = NULL;
            for (unsigned k = 0; k < d->num_valuators; k++) {
                XIScrollValuator *t = d->valuators + k;
                if (t->number == i) {
                    v = t;
                    break;
                }
            }
            if (!v) continue;
            scroll_valuator_found = true;
            if (!v->initialized) {
                v->initialized = true;
                if (!v->has_value) {
                    v->has_value = true;
                    v->value = value;
                    continue;
                }
                const double max_plausible_delta = 10. * (v->increment != 0. ? fabs(v->increment) : 1.);
                if (fabs(value - v->value) > max_plausible_delta) {
                    v->value = value;
                    continue;
                }
            }
            double delta = value - v->value;
            v->value = value;
            v->has_value = true;
            delta *= -1;
            double *off = v->is_vertical ? &yOffset : &xOffset;
            if (d->is_xwayland) {
                // Classified once all valuators in the event are known, below
                *off = v->increment != 0 ? delta / v->increment : delta;
                continue;
            }
            *off = delta;
            d->num_events++;
            if (!d->type_detected) {
                debug_input("Detecting scroll device type: delta: %.3f delta*120: %.3f v->increment: %.3f\n", delta, delta * 120, v->increment);
                if (v->increment == 120.) {
                    d->type_detected = true;
                    d->offset_type = GLFW_SCROLL_OFFEST_V120;
                    d->v120_offset_needs_scaling = false;
                } else {
                    if (number_has_fractional_part(delta)) {
                        if (is_multiple_of_v120_unit(delta)) {
                            d->type_detected = d->num_events > 2;
                            d->offset_type = GLFW_SCROLL_OFFEST_V120;
                            d->v120_offset_needs_scaling = v->increment == 1.;
                        } else {
                            d->type_detected = true;
                            d->offset_type = GLFW_SCROLL_OFFEST_HIGHRES;
                        }
                    } else {
                        d->type_detected = d->num_events > 2;
                        d->offset_type = GLFW_SCROLL_OFFSET_LINES;
                    }
                }
            }
            if (v->increment != 0) {
                if (d->offset_type == GLFW_SCROLL_OFFSET_LINES) {
                    *off /= v->increment;
                } else if (d->offset_type == GLFW_SCROLL_OFFEST_V120 && d->v120_offset_needs_scaling) {
                    // On XWayland, scroll deltas are in scroll-increment units (typically
                    // where increment=1.0 means one line or one v120).
                    *off *= 120.;
                }
            }
        }
        if (d->is_xwayland && (xOffset != 0 || yOffset != 0)) classify_xwayland_scroll(d, &xOffset, &yOffset);
        type = d->offset_type;
        if (xOffset != 0 || yOffset != 0) {
            // Get keyboard modifiers
            int mods = translateState(de->mods.effective);
            // Scale offsets by content scale
            GLFWScrollEvent ev = {
                .keyboard_modifiers = mods,
                .x_offset = xOffset * (type == GLFW_SCROLL_OFFEST_HIGHRES ? _glfw.x11.contentScaleX : 1),
                .y_offset = yOffset * (type == GLFW_SCROLL_OFFEST_HIGHRES ? _glfw.x11.contentScaleY : 1),
                .unscaled = {.x = xOffset, .y = yOffset},
                .offset_type = type,
                .source = d->is_finger_based ? GLFW_SCROLL_SOURCE_FINGER
                                             : (type == GLFW_SCROLL_OFFEST_HIGHRES ? GLFW_SCROLL_SOURCE_UNKNOWN : GLFW_SCROLL_SOURCE_WHEEL),
                .timestamp = event_time_ms_to_monotonic((uint32_t)de->time),
            };

            // For high-resolution, finger-based scrolling, use a timer to detect
            // the end of the gesture, for gesture phases and momentum scrolling
            if (d->is_finger_based && type == GLFW_SCROLL_OFFEST_HIGHRES) {
                const bool gesture_in_progress = x11_momentum_scroll_state.timer_id && x11_momentum_scroll_state.window_id == window->id;
                if (!gesture_in_progress) x11_cancel_scroll_gesture();
                ev.phase = gesture_in_progress ? GLFW_SCROLL_PHASE_CHANGED : GLFW_SCROLL_PHASE_BEGAN;
                // Reset the timer on each scroll event
                x11_cancel_momentum_scroll_timer();

                // Store the event for later use when timer fires
                x11_momentum_scroll_state.window_id = window->id;
                x11_momentum_scroll_state.last_event = ev;

                // Start timer
                x11_momentum_scroll_state.timer_id =
                    glfwAddTimer(ms_to_monotonic_t(momentum_scroll_gesture_detection_timeout_ms), false, x11_scroll_stop_timer_callback, NULL, NULL);

                // Send the scroll event through momentum handler
                glfw_handle_scroll_event_for_momentum(window, &ev, false, true);
            } else {
                // Regular mouse wheel scrolling - no momentum
                _glfwInputScroll(window, &ev);
            }
        }
    }
    if (scroll_valuator_found) _glfw.x11.xi.last_smooth_scroll_time = de->time;
    else {
        x11_cancel_scroll_gesture();
        glfw_cancel_momentum_scroll();
        handle_mouse_move_event(window, (int)de->event_x, (int)de->event_y, de->time);
    }
}

#define dnd _glfw.x11.xdnd
// Dropping of data onto window {{{

static void
end_drop(_GLFWwindow *window, GLFWDragOperationType op) {
    // XdndFinished must only be sent in response to XdndDrop
    if (!dnd.dropped || dnd.source == None) return;
    // The accepted flag tells the source the drop was performed successfully,
    // it uses it to decide, for example, whether to delete moved data.
    bool accepted = op != GLFW_DRAG_OPERATION_NONE;
    // Sources older than XDND version 5 and some newer ones, such as GTK 3,
    // ignore the action in XdndFinished and use the one from XdndStatus
    // instead, so if we said we would move but did not, report failure,
    // otherwise the source would delete data that was not moved.
    if (accepted && op != GLFW_DRAG_OPERATION_MOVE && dnd.status_action == _glfw.x11.XdndActionMove) accepted = false;
    // Conversely, if we said we would copy, do not tell the source we moved,
    // performing an action other than the one in the last XdndStatus is
    // discouraged by the spec and the user may have explicitly asked to copy.
    if (accepted && op == GLFW_DRAG_OPERATION_MOVE && dnd.status_action != _glfw.x11.XdndActionMove) op = GLFW_DRAG_OPERATION_COPY;
    XEvent reply = {ClientMessage};
    reply.xclient.window = dnd.source;
    reply.xclient.message_type = _glfw.x11.XdndFinished;
    reply.xclient.format = 32;
    reply.xclient.data.l[0] = window->x11.handle;
    reply.xclient.data.l[1] = accepted ? 1 : 0;
    reply.xclient.data.l[2] = None;
    if (dnd.version >= 5 && accepted) {
        switch (op) {
            case GLFW_DRAG_OPERATION_MOVE: reply.xclient.data.l[2] = _glfw.x11.XdndActionMove; break;
            default: reply.xclient.data.l[2] = _glfw.x11.XdndActionCopy; break;
        }
    }
    send_foreign_event(dnd.source, &reply);
    XFlush(_glfw.x11.display);
}


static int
drag_operation_for_action(Atom action) {
    if (action == _glfw.x11.XdndActionCopy) return GLFW_DRAG_OPERATION_COPY;
    if (action == _glfw.x11.XdndActionMove) return GLFW_DRAG_OPERATION_MOVE;
    if (action == _glfw.x11.XdndActionAsk) return GLFW_DRAG_OPERATION_GENERIC;
    return GLFW_DRAG_OPERATION_NONE;
}

// The action to tell the source we will perform. Sources such as GTK 3 decide
// whether to delete moved data based on this action, ignoring the action in
// XdndFinished, so only report move if the window wants to perform it.
static Atom
drop_status_action(const _GLFWwindow *window) {
    // Sources older than XDND version 5 treat every drop as successful, they
    // cannot be told that it failed, and use this action to decide whether to
    // delete moved data. The window may yet fail or copy instead, so never
    // offer them a move.
    if (dnd.version < 5) return _glfw.x11.XdndActionCopy;
    const int src = window->drop_operation.source_actions, allowed = window->drop_operation.allowed;
    const bool can_move = (src & GLFW_DRAG_OPERATION_MOVE) && (allowed & (GLFW_DRAG_OPERATION_MOVE | GLFW_DRAG_OPERATION_GENERIC));
    const bool can_copy = (src & GLFW_DRAG_OPERATION_COPY) && (allowed & (GLFW_DRAG_OPERATION_COPY | GLFW_DRAG_OPERATION_GENERIC));
    // Perform the action the user requested, for example, by pressing a
    // modifier key, if the window allows it
    const int requested = drag_operation_for_action(dnd.requested_action);
    if (requested == GLFW_DRAG_OPERATION_MOVE && can_move) return _glfw.x11.XdndActionMove;
    if (requested == GLFW_DRAG_OPERATION_COPY && can_copy) return _glfw.x11.XdndActionCopy;
    // Otherwise, pick from the actions the source lists, as GTK and Qt do
    if (window->drop_operation.preferred == GLFW_DRAG_OPERATION_MOVE && can_move) return _glfw.x11.XdndActionMove;
    if (can_copy) return _glfw.x11.XdndActionCopy;
    if (can_move) return _glfw.x11.XdndActionMove;
    return _glfw.x11.XdndActionCopy;
}

static void
update_drop_state(_GLFWwindow *window, size_t accepted_count) {
    dnd.copy_mimes_count = accepted_count;
    bool accepted = accepted_count > 0;
    dnd.drag_accepted = accepted;
    // The first entry in the accepted (sorted) copy is the preferred MIME.
    const char *new_preferred_mime = (accepted && dnd.copy_mimes) ? dnd.copy_mimes[0] : NULL;
    // Check if the preferred MIME changed
    bool mime_changed = strncmp(new_preferred_mime ? new_preferred_mime : "", dnd.format, arraysz(dnd.format)) != 0;
    if (mime_changed) {
        if (new_preferred_mime) strncpy(dnd.format, new_preferred_mime, arraysz(dnd.format) - 1);
        else dnd.format[0] = 0;
    }
    XEvent reply = {ClientMessage};
    reply.xclient.window = dnd.source;
    reply.xclient.message_type = _glfw.x11.XdndStatus;
    reply.xclient.format = 32;
    reply.xclient.data.l[0] = window->x11.handle;
    reply.xclient.data.l[2] = 0; // Specify an empty rectangle
    reply.xclient.data.l[3] = 0;

    dnd.status_action = None;
    if (accepted) {
        reply.xclient.data.l[1] = 1; // Accept with no rectangle
        if (_glfw.x11.xdnd.version >= 2) {
            dnd.status_action = drop_status_action(window);
            reply.xclient.data.l[4] = dnd.status_action;
        }
    }
    // Always send XdndStatus (accepted or rejected). XdndFinished must only be
    // sent after XdndDrop, never during drag motion — sending it here was
    // prematurely terminating the drag source when no MIME type was accepted.
    send_foreign_event(_glfw.x11.xdnd.source, &reply);
    XFlush(_glfw.x11.display);
}

static void
free_dnd_mimes(void) {
    // Free any previously cached MIME types
    if (dnd.mimes) {
        for (size_t j = 0; j < dnd.mimes_count; j++) {
            if (dnd.mimes[j]) XFree((void *)dnd.mimes[j]);
        }
        free(dnd.mimes);
        dnd.mimes = NULL;
        dnd.mimes_count = 0;
    }
    free(dnd.copy_mimes); // pointer array only; strings are owned by mimes[]
    dnd.copy_mimes = NULL;
    dnd.copy_mimes_count = 0;
}

// Reset the working copy of mimes so the next callback sees the full original
// list.  Returns false on allocation failure.
static bool
reset_dnd_copy_mimes(void) {
    if (dnd.mimes_count == 0) {
        dnd.copy_mimes_count = 0;
        return true;
    }
    if (!dnd.copy_mimes) {
        dnd.copy_mimes = malloc(dnd.mimes_count * sizeof(const char *));
        if (!dnd.copy_mimes) return false;
    }
    memcpy(dnd.copy_mimes, dnd.mimes, dnd.mimes_count * sizeof(const char *));
    dnd.copy_mimes_count = dnd.mimes_count;
    return true;
}

void
free_dnd_data(void) {
    dnd.source = None;
    dnd.target_window = None;
    dnd.drag_accepted = false;
    dnd.dropped = false;
    dnd.listed_source_actions = GLFW_DRAG_OPERATION_NONE;
    dnd.requested_action = None;
    dnd.status_action = None;
    free_dnd_mimes();
    if (dnd.selection_requests) {
        for (size_t i = 0; i < dnd.selection_requests_count; i++) {
            free(dnd.selection_requests[i].mime);
            if (dnd.selection_requests[i].data) XFree(dnd.selection_requests[i].data);
        }
        free(dnd.selection_requests);
        dnd.selection_requests = NULL;
    }
    dnd.selection_requests_count = 0;
    dnd.selection_requests_capacity = 0;
    dnd.format[0] = 0;
}

static void
update_dnd_mimes(XEvent *event) {
    unsigned long i, count;
    Atom *formats = NULL;
    const bool list = event->xclient.data.l[1] & 1;
    free_dnd_mimes();
    // Get the MIME types before calling the callback
    if (list) {
        count = _glfwGetWindowPropertyX11(dnd.source, _glfw.x11.XdndTypeList, XA_ATOM, (unsigned char **)&formats);
    } else {
        count = 3;
        formats = (Atom *)event->xclient.data.l + 2;
    }

    // Get atom names and store them in the xdnd structure
    char **atom_names = calloc(count, sizeof(char *));
    int valid_mime_count = 0;
    if (atom_names) {
        get_atom_names(formats, count, atom_names);
        // Compact the array to only valid MIME types
        for (i = 0; i < count; i++) {
            if (atom_names[i]) {
                if (valid_mime_count != (int)i) {
                    atom_names[valid_mime_count] = atom_names[i];
                    atom_names[i] = NULL;
                }
                valid_mime_count++;
            }
        }
        // Store the MIME types for later use
        dnd.mimes = (const char **)atom_names;
        dnd.mimes_count = valid_mime_count;
    }
    if (list && formats) XFree(formats);
}

void
_glfwPlatformEndDrop(GLFWwindow *w, GLFWDragOperationType op) {
    end_drop((_GLFWwindow *)w, op);
    free_dnd_data();
}


static void
read_source_action_list(void) {
    dnd.listed_source_actions = GLFW_DRAG_OPERATION_NONE;
    Atom *actions = NULL;
    unsigned long count = _glfwGetWindowPropertyX11(dnd.source, _glfw.x11.XdndActionList, XA_ATOM, (unsigned char **)&actions);
    if (actions) {
        for (unsigned long i = 0; i < count; i++) dnd.listed_source_actions |= drag_operation_for_action(actions[i]);
        XFree(actions);
    } else {
        // XdndActionList not present; default to copy only, the action
        // requested in XdndPosition is added to it
        dnd.listed_source_actions = GLFW_DRAG_OPERATION_COPY;
    }
}

static void
update_drop_source_actions(_GLFWwindow *window) {
    // The source allows the actions it lists and the action it requests
    window->drop_operation.source_actions = dnd.listed_source_actions | drag_operation_for_action(dnd.requested_action);
}

static void
drop_start(_GLFWwindow *window, XEvent *event) {
    // A drag operation has entered the window
    const int version = event->xclient.data.l[1] >> 24;
    if (version > _GLFW_XDND_VERSION) return;
    debug_input("Drop start on window: %llu\n", window->id);
    free_dnd_data();
    dnd.source = event->xclient.data.l[0];
    dnd.version = version;
    dnd.target_window = window->x11.handle;
    dnd.format[0] = 0;
    update_dnd_mimes(event);
    dnd.from_self = _glfw.x11.drag.source_window != None && dnd.source == _glfw.x11.drag.source_window;
    read_source_action_list();
    update_drop_source_actions(window);
    // XdndEnter carries no position, it arrives with the following
    // XdndPosition. Use the current pointer position so that the enter event
    // is not attributed to whatever is at the top left corner of the window.
    double xpos = 0, ypos = 0;
    _glfwPlatformGetCursorPos(window, &xpos, &ypos);
    if (reset_dnd_copy_mimes()) {
        size_t accepted_count = _glfwInputDropEvent(window, GLFW_DROP_ENTER, xpos, ypos, dnd.copy_mimes, dnd.copy_mimes_count, dnd.from_self);
        update_drop_state(window, accepted_count);
    }
}

static void
drop_leave(_GLFWwindow *window, XEvent *event UNUSED) {
    debug_input("Drop has left window: %llu\n", window->id);
    // The drag operation has left the window
    _glfwInputDropEvent(window, GLFW_DROP_LEAVE, 0, 0, NULL, 0, dnd.from_self);
    if (!dnd.dropped) { free_dnd_data(); }
}

static void
drop_move(_GLFWwindow *window, XEvent *event) {
    // The drag operation has moved over the window
    if (_glfw.x11.xdnd.version > _GLFW_XDND_VERSION) return;
    debug_input("Drop moving in window: %llu\n", window->id);

    const int xabs = (event->xclient.data.l[2] >> 16) & 0xffff;
    const int yabs = (event->xclient.data.l[2]) & 0xffff;
    Window dummy;
    int xpos = 0, ypos = 0;
    _glfwPushErrorTrapX11();
    XTranslateCoordinates(_glfw.x11.display, _glfw.x11.root, window->x11.handle, xabs, yabs, &xpos, &ypos, &dummy);
    int x_error = _glfwPopErrorTrapX11();
    if (x_error != Success) _glfwInputErrorX11(GLFW_PLATFORM_ERROR, x_error, "X11: Failed to get DND event position");
    _glfwInputCursorPos(window, xpos, ypos, 0);
    // The requested action can change during the drag, for example, when the
    // user presses a modifier key
    dnd.requested_action = _glfw.x11.xdnd.version >= 2 ? (Atom)event->xclient.data.l[4] : None;
    update_drop_source_actions(window);
    if (reset_dnd_copy_mimes()) {
        size_t mimes_count = _glfwInputDropEvent(window, GLFW_DROP_MOVE, xpos, ypos, dnd.copy_mimes, dnd.copy_mimes_count, dnd.from_self);
        update_drop_state(window, mimes_count);
    }
}

void
_glfwPlatformRequestDropUpdate(_GLFWwindow *window) {
    // Check if there's an active drag over this window
    if (dnd.source == None || dnd.target_window != window->x11.handle) return;
    // Call the drag callback with STATUS_UPDATE event to get updated state
    // Position values are not valid for this event type
    if (reset_dnd_copy_mimes()) {
        size_t mimes_count = _glfwInputDropEvent(window, GLFW_DROP_STATUS_UPDATE, 0, 0, dnd.copy_mimes, dnd.copy_mimes_count, dnd.from_self);
        update_drop_state(window, mimes_count);
    }
}


static void
drop(_GLFWwindow *window, XEvent *event) {
    debug_input("Drop dropped on window: %llu\n", window->id);
    // The drag operation has finished by dropping on the window
    if (dnd.version > _GLFW_XDND_VERSION || dnd.version < 2) return;
    dnd.dropped = true;
    dnd.drop_time = (unsigned long)event->xclient.data.l[2];
    if (!reset_dnd_copy_mimes()) return;
    size_t num_accepted = _glfwInputDropEvent(window, GLFW_DROP_DROP, 0, 0, dnd.copy_mimes, dnd.copy_mimes_count, dnd.from_self);
    if (!dnd.copy_mimes) return;
    for (size_t i = 0; i < num_accepted; i++) _glfwPlatformRequestDropData(window, dnd.copy_mimes[i]);
}

static void
request_selection(_GLFWwindow *window, XdndSelectionRequest *r) {
    Atom target_atom = XInternAtom(_glfw.x11.display, r->mime, False);
    XConvertSelection(_glfw.x11.display, _glfw.x11.XdndSelection, target_atom, _glfw.x11.XdndSelection, window->x11.handle, dnd.drop_time);
    XFlush(_glfw.x11.display);
    r->inflight = true;
}

typedef struct {
    char *mime;
    GLFWid window_id;
} notify_data;

static void
free_notify_data(unsigned long long timer_id UNUSED, void *x) {
    notify_data *d = x;
    free(d->mime);
    free(x);
}

static void
notify_drop_data_available(unsigned long long timer_id UNUSED, void *x) {
    notify_data *d = x;
    const char *mimes[1] = {d->mime};
    _GLFWwindow *window = _glfwWindowForId(d->window_id);
    if (window) _glfwInputDropEvent(window, GLFW_DROP_DATA_AVAILABLE, 0, 0, mimes, 1, dnd.from_self);
}

ssize_t
_glfwPlatformReadAvailableDropData(GLFWwindow *w, GLFWDropEvent *ev, char *buffer, size_t sz) {
    _GLFWwindow *window = (_GLFWwindow *)w;
    const char *mime = ev->mimes[0];
    for (size_t i = 0; i < dnd.selection_requests_count; i++) {
        XdndSelectionRequest *r = dnd.selection_requests + i;
        if (strcmp(r->mime, mime) == 0) {
            if (!r->got_data) return -EINVAL;
            if (r->offset >= r->size) return 0;
            size_t to_read = MIN(sz, r->size - r->offset);
            memcpy(buffer, r->data, to_read);
            r->offset += to_read;
            if (to_read) {
                notify_data *d = malloc(sizeof(notify_data));
                if (d) {
                    d->mime = _glfw_strdup(mime);
                    d->window_id = window->id;
                    _glfwPlatformAddTimer(0, false, notify_drop_data_available, d, free_notify_data);
                }
            }
            return to_read;
        }
    }
    return -ENOENT;
}

static XdndSelectionRequest *
inflight_selection_request(void) {
    for (size_t i = 0; i < dnd.selection_requests_count; i++) {
        XdndSelectionRequest *r = dnd.selection_requests + i;
        if (r->inflight) return r;
    }
    return NULL;
}

int
_glfwPlatformRequestDropData(_GLFWwindow *window, const char *mime) {
    if (!dnd.mimes) return EINVAL;
    for (size_t i = 0; i < dnd.selection_requests_count; i++) {
        XdndSelectionRequest *r = dnd.selection_requests + i;
        if (strcmp(r->mime, mime) == 0) {
            if (r->got_data) {
                r->offset = 0;
                const char *mimes[1] = {mime};
                _glfwInputDropEvent(window, GLFW_DROP_DATA_AVAILABLE, 0, 0, mimes, 1, dnd.from_self);
            }
            return 0;
        }
    }
    if (!dnd.selection_requests || dnd.selection_requests_count + 1 >= dnd.selection_requests_capacity) {
        dnd.selection_requests_capacity = dnd.selection_requests_count + 8;
        dnd.selection_requests = realloc(dnd.selection_requests, sizeof(dnd.selection_requests[0]) * dnd.selection_requests_capacity);
        if (!dnd.selection_requests) return ENOMEM;
    }
    XdndSelectionRequest *r = dnd.selection_requests + dnd.selection_requests_count++;
    memset(r, 0, sizeof(r[0]));
    r->mime = _glfw_strdup(mime);
    if (!inflight_selection_request()) request_selection(window, r);
    return 0;
}

static void
drop_selection_notify(_GLFWwindow *window, XEvent *event) { // requested drop data is available
    XdndSelectionRequest *r = inflight_selection_request();
    if (!r) return;
    r->size = _glfwGetWindowPropertyX11(event->xselection.requestor, event->xselection.property, event->xselection.target, &r->data);
    r->inflight = false;
    r->got_data = true;
    const char *mimes[1] = {r->mime};
    _glfwInputDropEvent(window, GLFW_DROP_DATA_AVAILABLE, 0, 0, mimes, 1, dnd.from_self);
    for (size_t i = 0; i < dnd.selection_requests_count; i++) {
        XdndSelectionRequest *r = dnd.selection_requests + i;
        if (!r->got_data) {
            request_selection(window, r);
            break;
        }
    }
}


// }}}
#undef dnd

// A reloaded xkb state is seeded from the server's *current* modifiers, which
// can be ahead of the queued key event that triggered the reload (e.g. a device
// switch followed by a burst of XTEST keys from a text expander), making earlier
// queued keys appear shifted. Re-seed from the event's own state instead. Only
// the effective mask is known here; the next XkbStateNotify restores the split.
static void
seed_xkb_modifiers_from_key_event(const XKeyEvent *ev) {
    // the low 8 bits of the core state are the real modifiers, which are xkb modifier indices 0-7
    glfw_xkb_update_modifiers(&_glfw.x11.xkb, ev->state & 0xff, 0, 0, 0, 0, XkbGroupForCoreState(ev->state));
}

// Process the specified X event
//
static void
processEvent(XEvent *event) {
    static bool keymap_dirty = false;
// after_reload is run only if the keymap was successfully reloaded
#define UPDATE_KEYMAP_IF_NEEDED(after_reload)                            \
    if (keymap_dirty) {                                                  \
        keymap_dirty = false;                                            \
        if (glfw_xkb_compile_keymap(&_glfw.x11.xkb, NULL)) after_reload; \
    }

    if (_glfw.x11.randr.available) {
        if (event->type == _glfw.x11.randr.eventBase + RRNotify) {
            XRRUpdateConfiguration(event);
            _glfwPollMonitorsX11();
            return;
        }
    }

    if (event->type == PropertyNotify && event->xproperty.window == _glfw.x11.root && event->xproperty.atom == _glfw.x11.RESOURCE_MANAGER) {
        onConfigChange();
        return;
    }

    if (event->type == GenericEvent) {
        if (_glfw.x11.xi.available && event->xcookie.extension == _glfw.x11.xi.majorOpcode) {
            if (XGetEventData(_glfw.x11.display, &event->xcookie)) {
                // Handle XI_RawMotion for disabled cursor
                if (event->xcookie.evtype == XI_RawMotion) {
                    _GLFWwindow *window = _glfw.x11.disabledCursorWindow;
                    if (window && window->rawMouseMotion) {
                        XIRawEvent *re = event->xcookie.data;
                        if (re->valuators.mask_len) {
                            const double *values = re->raw_values;
                            double xpos = window->virtualCursorPosX;
                            double ypos = window->virtualCursorPosY;

                            if (XIMaskIsSet(re->valuators.mask, 0)) {
                                xpos += *values;
                                values++;
                            }

                            if (XIMaskIsSet(re->valuators.mask, 1)) ypos += *values;

                            _glfwInputCursorPos(window, xpos, ypos, event_time_ms_to_monotonic((uint32_t)re->time));
                        }
                    }
                }
                // Handle XI_Motion for smooth scrolling
                else if (event->xcookie.evtype == XI_Motion) {
                    XIDeviceEvent *de = (XIDeviceEvent *)event->xcookie.data;
                    if (de->deviceid != _glfw.x11.xi.master_pointer_id) {
                        // Find the window for this event
                        _GLFWwindow *window = NULL;
                        if (XFindContext(_glfw.x11.display, de->event, _glfw.x11.context, (XPointer *)&window) == 0) handle_xi_motion_event(window, de);
                    }
                }
                // Handle XI_HierarchyChanged for device hotplug
                else if (event->xcookie.evtype == XI_HierarchyChanged) {
                    XIHierarchyEvent *he = (XIHierarchyEvent *)event->xcookie.data;
                    // Check if any devices were added or removed
                    for (int i = 0; i < he->num_info; i++) {
                        if (he->info[i].flags & (XISlaveAdded | XISlaveRemoved | XIMasterAdded | XIMasterRemoved | XIDeviceEnabled | XIDeviceDisabled)) {
                            // Re-read scroll devices when devices are added, removed, enabled or disabled
                            // and update the smooth scrolling event selection on existing windows
                            read_xi_scroll_devices();
                            for (_GLFWwindow *w = _glfw.windowListHead; w; w = w->next) {
                                if (w->x11.handle) updateSmoothScrolling(w);
                            }
                            break;
                        }
                    }
                }
                XFreeEventData(_glfw.x11.display, &event->xcookie);
            }
        }

        return;
    }

    if (event->type == SelectionClear) {
        handleSelectionClear(event);
        return;
    } else if (event->type == SelectionRequest) {
        handleSelectionRequest(event);
        return;
    } else if (event->type == _glfw.x11.xkb.eventBase) {
        XkbEvent *kb_event = (XkbEvent *)event;
        if (kb_event->any.device != (unsigned int)_glfw.x11.xkb.keyboard_device_id) return;
        switch (kb_event->any.xkb_type) {
            case XkbNewKeyboardNotify: {
                XkbNewKeyboardNotifyEvent *newkb_event = (XkbNewKeyboardNotifyEvent *)kb_event;
                if (_glfw.hints.init.debugKeyboard)
                    printf(
                        "Got XkbNewKeyboardNotify event with changes: key codes: %d geometry: %d device id: %d\n",
                        !!(newkb_event->changed & XkbNKN_KeycodesMask),
                        !!(newkb_event->changed & XkbNKN_GeometryMask),
                        !!(newkb_event->changed & XkbNKN_DeviceIDMask));
                if (newkb_event->changed & XkbNKN_DeviceIDMask) {
                    keymap_dirty = true;
                    if (!glfw_xkb_update_x11_keyboard_id(&_glfw.x11.xkb)) return;
                }
                if (newkb_event->changed & XkbNKN_KeycodesMask) { keymap_dirty = true; }
                return;
            }
            case XkbMapNotify: {
                if (_glfw.hints.init.debugKeyboard) printf("Got XkbMapNotify event, keymaps will be reloaded\n");
                keymap_dirty = true;
                return;
            }
            case XkbStateNotify: {
                UPDATE_KEYMAP_IF_NEEDED((void)0);
                XkbStateNotifyEvent *state_event = (XkbStateNotifyEvent *)kb_event;
                glfw_xkb_update_modifiers(
                    &_glfw.x11.xkb,
                    state_event->base_mods,
                    state_event->latched_mods,
                    state_event->locked_mods,
                    state_event->base_group,
                    state_event->latched_group,
                    state_event->locked_group);
                return;
            }
        }
        return;
    }

    _GLFWwindow *window = NULL;
    if (XFindContext(_glfw.x11.display, event->xany.window, _glfw.x11.context, (XPointer *)&window) != 0) {
        // This is an event for a window that has already been destroyed
        return;
    }

    switch (event->type) {
        case ReparentNotify: {
            window->x11.parent = event->xreparent.parent;
            return;
        }

        case KeyPress: {
            UPDATE_KEYMAP_IF_NEEDED(seed_xkb_modifiers_from_key_event(&event->xkey));
            x11_cancel_scroll_gesture();
            glfw_cancel_momentum_scroll();
            glfw_xkb_handle_x11_key_event(window, &_glfw.x11.xkb, &event->xkey, GLFW_PRESS);
            return;
        }

        case KeyRelease: {
            UPDATE_KEYMAP_IF_NEEDED(seed_xkb_modifiers_from_key_event(&event->xkey));
            x11_cancel_scroll_gesture();
            glfw_cancel_momentum_scroll();
            if (!_glfw.x11.xkb.detectable) {
                // HACK: Key repeat events will arrive as KeyRelease/KeyPress
                //       pairs with similar or identical time stamps
                //       The key repeat logic in _glfwInputKey expects only key
                //       presses to repeat, so detect and discard release events
                if (XEventsQueued(_glfw.x11.display, QueuedAfterReading)) {
                    XEvent next;
                    XPeekEvent(_glfw.x11.display, &next);

                    if (next.type == KeyPress && next.xkey.window == event->xkey.window && next.xkey.keycode == event->xkey.keycode) {
                        // HACK: The time of repeat events sometimes doesn't
                        //       match that of the press event, so add an
                        //       epsilon
                        //       Toshiyuki Takahashi can press a button
                        //       16 times per second so it's fairly safe to
                        //       assume that no human is pressing the key 50
                        //       times per second (value is ms)
                        if ((next.xkey.time - event->xkey.time) < 20) {
                            // This is very likely a server-generated key repeat
                            // event, so ignore it
                            return;
                        }
                    }
                }
            }

            glfw_xkb_handle_x11_key_event(window, &_glfw.x11.xkb, &event->xkey, GLFW_RELEASE);
            return;
        }

        case ButtonPress: {
            const int mods = translateState(event->xbutton.state);

#define cancel_momentum()        \
    x11_cancel_scroll_gesture(); \
    glfw_cancel_momentum_scroll()

            if (event->xbutton.button == Button1) {
                cancel_momentum();
                _glfwInputMouseClick(window, GLFW_MOUSE_BUTTON_LEFT, GLFW_PRESS, mods, event_time_ms_to_monotonic((uint32_t)event->xbutton.time));
            } else if (event->xbutton.button == Button2) {
                cancel_momentum();
                _glfwInputMouseClick(window, GLFW_MOUSE_BUTTON_MIDDLE, GLFW_PRESS, mods, event_time_ms_to_monotonic((uint32_t)event->xbutton.time));
            } else if (event->xbutton.button == Button3) {
                cancel_momentum();
                _glfwInputMouseClick(window, GLFW_MOUSE_BUTTON_RIGHT, GLFW_PRESS, mods, event_time_ms_to_monotonic((uint32_t)event->xbutton.time));
            }

            // Modern X provides scroll events as mouse button presses. Ignore
            // the ones the server emulated from smooth scroll valuators, as those
            // have already been handled via XI_Motion. Other wheel button presses,
            // such as from XTEST (x11vnc, xdotool) are handled normally.
            else if (event->xbutton.button == Button4) {
                if (!isEmulatedScrollButton(&event->xbutton))
                    _glfwInputScroll(
                        window,
                        &(GLFWScrollEvent){
                            .keyboard_modifiers = mods,
                            .source = GLFW_SCROLL_SOURCE_WHEEL,
                            .y_offset = 1,
                            .unscaled.y = 1,
                            .timestamp = event_time_ms_to_monotonic((uint32_t)event->xbutton.time)});
            } else if (event->xbutton.button == Button5) {
                if (!isEmulatedScrollButton(&event->xbutton))
                    _glfwInputScroll(
                        window,
                        &(GLFWScrollEvent){
                            .keyboard_modifiers = mods,
                            .source = GLFW_SCROLL_SOURCE_WHEEL,
                            .y_offset = -1,
                            .unscaled.y = -1,
                            .timestamp = event_time_ms_to_monotonic((uint32_t)event->xbutton.time)});
            } else if (event->xbutton.button == Button6) {
                if (!isEmulatedScrollButton(&event->xbutton))
                    _glfwInputScroll(
                        window,
                        &(GLFWScrollEvent){
                            .keyboard_modifiers = mods,
                            .source = GLFW_SCROLL_SOURCE_WHEEL,
                            .x_offset = 1,
                            .unscaled.x = 1,
                            .timestamp = event_time_ms_to_monotonic((uint32_t)event->xbutton.time)});
            } else if (event->xbutton.button == Button7) {
                if (!isEmulatedScrollButton(&event->xbutton))
                    _glfwInputScroll(
                        window,
                        &(GLFWScrollEvent){
                            .keyboard_modifiers = mods,
                            .source = GLFW_SCROLL_SOURCE_WHEEL,
                            .x_offset = -1,
                            .unscaled.x = -1,
                            .timestamp = event_time_ms_to_monotonic((uint32_t)event->xbutton.time)});
            }

            else {
                cancel_momentum();
                // Additional buttons after 7 are treated as regular buttons
                // We subtract 4 to fill the gap left by scroll input above
                _glfwInputMouseClick(window, event->xbutton.button - Button1 - 4, GLFW_PRESS, mods, event_time_ms_to_monotonic((uint32_t)event->xbutton.time));
            }

            return;
        }

        case ButtonRelease: {
            const int mods = translateState(event->xbutton.state);

            // Handle drag drop on button release
            if (_glfw.x11.drag.active && event->xbutton.button == Button1) {
                handle_drag_button_release(event->xbutton.time);
                return;
            }

            if (event->xbutton.button == Button1) {
                cancel_momentum();
                _glfwInputMouseClick(window, GLFW_MOUSE_BUTTON_LEFT, GLFW_RELEASE, mods, event_time_ms_to_monotonic((uint32_t)event->xbutton.time));
            } else if (event->xbutton.button == Button2) {
                cancel_momentum();
                _glfwInputMouseClick(window, GLFW_MOUSE_BUTTON_MIDDLE, GLFW_RELEASE, mods, event_time_ms_to_monotonic((uint32_t)event->xbutton.time));
            } else if (event->xbutton.button == Button3) {
                cancel_momentum();
                _glfwInputMouseClick(window, GLFW_MOUSE_BUTTON_RIGHT, GLFW_RELEASE, mods, event_time_ms_to_monotonic((uint32_t)event->xbutton.time));
            } else if (event->xbutton.button > Button7) {
                cancel_momentum();
                // Additional buttons after 7 are treated as regular buttons
                // We subtract 4 to fill the gap left by scroll input above
                _glfwInputMouseClick(
                    window, event->xbutton.button - Button1 - 4, GLFW_RELEASE, mods, event_time_ms_to_monotonic((uint32_t)event->xbutton.time));
            }

            return;
#undef cancel_momentum
        }

        case EnterNotify: {
            // XEnterWindowEvent is XCrossingEvent
            const int x = event->xcrossing.x;
            const int y = event->xcrossing.y;

            // HACK: This is a workaround for WMs (KWM, Fluxbox) that otherwise
            //       ignore the defined cursor for hidden cursor mode
            if (window->cursorMode == GLFW_CURSOR_HIDDEN) updateCursorImage(window);

            _glfwInputCursorEnter(window, true);
            _glfwInputCursorPos(window, x, y, event_time_ms_to_monotonic((uint32_t)event->xcrossing.time));

            window->x11.lastCursorPosX = x;
            window->x11.lastCursorPosY = y;
            return;
        }

        case LeaveNotify: {
            if (event->xcrossing.mode == NotifyNormal && event->xcrossing.detail != NotifyInferior) resetScrollValuators();
            _glfwInputCursorEnter(window, false);
            return;
        }

        case MotionNotify: {
            // Handle drag motion
            if (_glfw.x11.drag.active) {
                int root_x, root_y;
                Window child;
                XTranslateCoordinates(_glfw.x11.display, event->xmotion.window, _glfw.x11.root, event->xmotion.x, event->xmotion.y, &root_x, &root_y, &child);
                handle_drag_motion(root_x, root_y, event->xmotion.time);
            }

            x11_cancel_scroll_gesture();
            glfw_cancel_momentum_scroll();
            handle_mouse_move_event(window, event->xmotion.x, event->xmotion.y, event->xmotion.time);
            return;
        }

        case ConfigureNotify: {
            if (event->xconfigure.width != window->x11.width || event->xconfigure.height != window->x11.height) {
                debug_rendering(
                    "Window resized to: %d %d from: %d %d\n", event->xconfigure.width, event->xconfigure.height, window->x11.width, window->x11.height);
                _glfwInputFramebufferSize(window, event->xconfigure.width, event->xconfigure.height);

                _glfwInputWindowSize(window, event->xconfigure.width, event->xconfigure.height);

                window->x11.width = event->xconfigure.width;
                window->x11.height = event->xconfigure.height;
            }

            int xpos = event->xconfigure.x;
            int ypos = event->xconfigure.y;

            // NOTE: ConfigureNotify events from the server are in local
            //       coordinates, so if we are reparented we need to translate
            //       the position into root (screen) coordinates
            if (!event->xany.send_event && window->x11.parent != _glfw.x11.root) {
                Window dummy;
                _glfwPushErrorTrapX11();
                XTranslateCoordinates(_glfw.x11.display, window->x11.parent, _glfw.x11.root, xpos, ypos, &xpos, &ypos, &dummy);
                int x_error = _glfwPopErrorTrapX11();
                if (x_error != Success) {
                    _glfwInputErrorX11(GLFW_PLATFORM_ERROR, x_error, "X11: Failed to translate ConfigureNotify co-ords for reparented window");
                    return;
                }
            }
            if (xpos != window->x11.xpos || ypos != window->x11.ypos) {
                debug_rendering("Window moved to: %d %d from: %d %d\n", xpos, ypos, window->x11.xpos, window->x11.xpos);
                _glfwInputWindowPos(window, xpos, ypos);
                window->x11.xpos = xpos;
                window->x11.ypos = ypos;
            }

            return;
        }

        case ClientMessage: {
            // Custom client message, probably from the window manager

            if (event->xclient.message_type == None) return;
            if (event->xclient.message_type == _glfw.x11.WM_PROTOCOLS) {
                const Atom protocol = event->xclient.data.l[0];
                if (protocol == None) return;

                if (protocol == _glfw.x11.WM_DELETE_WINDOW) {
                    // The window manager was asked to close the window, for
                    // example by the user pressing a 'close' window decoration
                    // button
                    _glfwInputWindowCloseRequest(window);
                } else if (protocol == _glfw.x11.NET_WM_PING) {
                    // The window manager is pinging the application to ensure
                    // it's still responding to events

                    XEvent reply = *event;
                    reply.xclient.window = _glfw.x11.root;

                    XSendEvent(_glfw.x11.display, _glfw.x11.root, False, SubstructureNotifyMask | SubstructureRedirectMask, &reply);
                }
            } else if (event->xclient.message_type == _glfw.x11.XdndEnter) {
                drop_start(window, event);
            } else if (event->xclient.message_type == _glfw.x11.XdndDrop) {
                drop(window, event);
            } else if (event->xclient.message_type == _glfw.x11.XdndLeave) {
                drop_leave(window, event);
            } else if (event->xclient.message_type == _glfw.x11.XdndPosition) {
                drop_move(window, event);
            } else if (event->xclient.message_type == _glfw.x11.XdndStatus) {
                handle_xdnd_status(&event->xclient);
            } else if (event->xclient.message_type == _glfw.x11.XdndFinished) {
                handle_xdnd_finished(&event->xclient);
            }
            return;
        }

        case SelectionNotify:
            if (event->type == SelectionNotify && event->xselection.selection == _glfw.x11.XdndSelection &&
                event->xselection.property == _glfw.x11.XdndSelection)
                drop_selection_notify(window, event);
            return;

        case FocusIn: {
            if (event->xfocus.mode == NotifyGrab || event->xfocus.mode == NotifyUngrab) {
                // Ignore focus events from popup indicator windows, window menu
                // key chords and window dragging
                return;
            }
            if (event->xfocus.detail == NotifyPointer) {
                // Ignore focus events for the window under the pointer when the
                // focus is set to PointerRoot or None
                return;
            }

            if (window->cursorMode == GLFW_CURSOR_DISABLED) disableCursor(window);

            _glfwInputWindowFocus(window, true);
            return;
        }

        case FocusOut: {
            if (event->xfocus.mode == NotifyGrab || event->xfocus.mode == NotifyUngrab) {
                // Ignore focus events from popup indicator windows, window menu
                // key chords and window dragging
                return;
            }
            if (event->xfocus.detail == NotifyPointer) {
                // Ignore focus events for the window under the pointer when the
                // focus is set to PointerRoot or None
                return;
            }

            if (window->cursorMode == GLFW_CURSOR_DISABLED) enableCursor(window);

            if (window->monitor && window->autoIconify) _glfwPlatformIconifyWindow(window);

            resetScrollValuators();
            _glfwInputWindowFocus(window, false);
            return;
        }

        case Expose: {
            _glfwInputWindowDamage(window);
            return;
        }

        case PropertyNotify: {
            if (event->xproperty.state != PropertyNewValue) return;

            if (event->xproperty.atom == _glfw.x11.WM_STATE) {
                const int state = getWindowState(window);
                if (state != IconicState && state != NormalState) return;

                const bool iconified = (state == IconicState);
                if (window->x11.iconified != iconified) {
                    if (window->monitor) {
                        if (iconified) releaseMonitor(window);
                        else acquireMonitor(window);
                    }

                    window->x11.iconified = iconified;
                    _glfwInputWindowIconify(window, iconified);
                }
            } else if (event->xproperty.atom == _glfw.x11.NET_WM_STATE) {
                const bool maximized = _glfwPlatformWindowMaximized(window);
                if (window->x11.maximized != maximized) {
                    window->x11.maximized = maximized;
                    int width, height;
                    _glfwPlatformGetWindowSize(window, &width, &height);
                    updateNormalHints(window, width, height);
                    _glfwInputWindowMaximize(window, maximized);
                }
            }

            return;
        }

        case DestroyNotify: return;
    }
#undef UPDATE_KEYMAP_IF_NEEDED
}


//////////////////////////////////////////////////////////////////////////
//////                       GLFW internal API                      //////
//////////////////////////////////////////////////////////////////////////

// Retrieve a single window property of the specified type
// Inspired by fghGetWindowProperty from freeglut
//
unsigned long
_glfwGetWindowPropertyX11(Window window, Atom property, Atom type, unsigned char **value) {
    Atom actualType;
    int actualFormat;
    unsigned long itemCount = 0, bytesAfter;
    *value = NULL;

    // The window may belong to another client and have been destroyed. Xlib
    // leaves the output parameters unset on failure.
    _glfwPushErrorTrapX11();
    const int status =
        XGetWindowProperty(_glfw.x11.display, window, property, 0, LONG_MAX, False, type, &actualType, &actualFormat, &itemCount, &bytesAfter, value);
    _glfwPopErrorTrapIgnoredX11();
    if (status != Success) {
        *value = NULL;
        return 0;
    }
    return itemCount;
}

bool
_glfwIsVisualTransparentX11(Visual *visual) {
    if (!_glfw.x11.xrender.available) return false;

    XRenderPictFormat *pf = XRenderFindVisualFormat(_glfw.x11.display, visual);
    return pf && pf->direct.alphaMask;
}

// Push contents of our selection to clipboard manager
//
void
_glfwPushSelectionToManagerX11(void) {
    XConvertSelection(_glfw.x11.display, _glfw.x11.CLIPBOARD_MANAGER, _glfw.x11.SAVE_TARGETS, None, _glfw.x11.helperWindowHandle, CurrentTime);

    for (;;) {
        XEvent event;

        while (XCheckIfEvent(_glfw.x11.display, &event, isSelectionEvent, NULL)) {
            switch (event.type) {
                case SelectionRequest: handleSelectionRequest(&event); break;

                case SelectionClear: handleSelectionClear(&event); break;

                case SelectionNotify: {
                    if (event.xselection.target == _glfw.x11.SAVE_TARGETS) {
                        // This means one of two things; either the selection
                        // was not owned, which means there is no clipboard
                        // manager, or the transfer to the clipboard manager has
                        // completed
                        // In either case, it means we are done here
                        return;
                    }

                    break;
                }
            }
        }

        waitForX11Event(-1);
    }
}


//////////////////////////////////////////////////////////////////////////
//////                       GLFW platform API                      //////
//////////////////////////////////////////////////////////////////////////

int
_glfwPlatformCreateWindow(_GLFWwindow *window, const _GLFWwndconfig *wndconfig, const _GLFWfbconfig *fbconfig UNUSED, const GLFWLayerShellConfig *lsc) {
    Visual *visual = NULL;
    int depth = 0;
    if (lsc) {
        window->x11.layer_shell.is_active = true;
        window->x11.layer_shell.config = *lsc;
    } else window->x11.layer_shell.is_active = false;

    if (wndconfig->x11.visualID) {
        // The visual chosen by the GPU driver
        XVisualInfo desired = {.visualid = wndconfig->x11.visualID, .screen = _glfw.x11.screen};
        int count = 0;
        XVisualInfo *result = XGetVisualInfo(_glfw.x11.display, VisualIDMask | VisualScreenMask, &desired, &count);
        if (!result || !count) {
            if (result) XFree(result);
            _glfwInputError(GLFW_PLATFORM_ERROR, "X11: Failed to find the visual with id: 0x%lx", wndconfig->x11.visualID);
            return false;
        }
        visual = result->visual;
        depth = result->depth;
        XFree(result);
    } else {
        visual = DefaultVisual(_glfw.x11.display, _glfw.x11.screen);
        depth = DefaultDepth(_glfw.x11.display, _glfw.x11.screen);
    }

    if (!createNativeWindow(window, wndconfig, visual, depth)) return false;

    if (window->monitor) {
        _glfwPlatformShowWindow(window, false);
        updateWindowMode(window);
        acquireMonitor(window);
    }

    XFlush(_glfw.x11.display);
    return true;
}

void
_glfwPlatformDestroyWindow(_GLFWwindow *window) {
    if (_glfw.x11.disabledCursorWindow == window) _glfw.x11.disabledCursorWindow = NULL;

    if (window->monitor) releaseMonitor(window);

    destroyPresentEvents(window);
    window->x11.frame.callback = NULL;

    if (window->x11.handle) {
        XDeleteContext(_glfw.x11.display, window->x11.handle, _glfw.x11.context);
        XUnmapWindow(_glfw.x11.display, window->x11.handle);
        XDestroyWindow(_glfw.x11.display, window->x11.handle);
        window->x11.handle = (Window)0;
    }

    if (window->x11.colormap) {
        XFreeColormap(_glfw.x11.display, window->x11.colormap);
        window->x11.colormap = (Colormap)0;
    }

    XFlush(_glfw.x11.display);
}

const GLFWLayerShellConfig *
_glfwPlatformGetLayerShellConfig(_GLFWwindow *window) {
    return &window->x11.layer_shell.config;
}

bool
_glfwPlatformSetLayerShellConfig(_GLFWwindow *window, const GLFWLayerShellConfig *value) {
    if (value) window->x11.layer_shell.config = *value;
    WindowGeometry wg = calculate_layer_geometry(window);
    update_wm_hints(window, &wg, NULL);
    return false;
}

void
_glfwPlatformSetWindowTitle(_GLFWwindow *window, const char *title) {
#if defined(X_HAVE_UTF8_STRING)
    Xutf8SetWMProperties(_glfw.x11.display, window->x11.handle, title, title, NULL, 0, NULL, NULL, NULL);
#else
    // This may be a slightly better fallback than using XStoreName and
    // XSetIconName, which always store their arguments using STRING
    XmbSetWMProperties(_glfw.x11.display, window->x11.handle, title, title, NULL, 0, NULL, NULL, NULL);
#endif

    XChangeProperty(
        _glfw.x11.display, window->x11.handle, _glfw.x11.NET_WM_NAME, _glfw.x11.UTF8_STRING, 8, PropModeReplace, (unsigned char *)title, strlen(title));

    XChangeProperty(
        _glfw.x11.display, window->x11.handle, _glfw.x11.NET_WM_ICON_NAME, _glfw.x11.UTF8_STRING, 8, PropModeReplace, (unsigned char *)title, strlen(title));

    XFlush(_glfw.x11.display);
}

void
_glfwPlatformSetWindowIcon(_GLFWwindow *window, int count, const GLFWimage *images) {
    if (count) {
        int i, j, longCount = 0;

        for (i = 0; i < count; i++) longCount += 2 + images[i].width * images[i].height;

        unsigned long *icon = calloc(longCount, sizeof(unsigned long));
        unsigned long *target = icon;

        for (i = 0; i < count; i++) {
            *target++ = images[i].width;
            *target++ = images[i].height;

            for (j = 0; j < images[i].width * images[i].height; j++) {
                const unsigned char *p = images->pixels + j * 4;
                const unsigned char r = *p++, g = *p++, b = *p++, a = *p++;
                *target++ = a << 24 | (r << 16) | (g << 8) | b;
            }
        }

        XChangeProperty(_glfw.x11.display, window->x11.handle, _glfw.x11.NET_WM_ICON, XA_CARDINAL, 32, PropModeReplace, (unsigned char *)icon, longCount);

        free(icon);
    } else {
        XDeleteProperty(_glfw.x11.display, window->x11.handle, _glfw.x11.NET_WM_ICON);
    }

    XFlush(_glfw.x11.display);
}

void
_glfwPlatformGetWindowPos(_GLFWwindow *window, int *xpos, int *ypos) {
    Window dummy;
    int x = 0, y = 0;

    _glfwPushErrorTrapX11();
    XTranslateCoordinates(_glfw.x11.display, window->x11.handle, _glfw.x11.root, 0, 0, &x, &y, &dummy);
    int x_error = _glfwPopErrorTrapX11();
    if (x_error != Success) _glfwInputErrorX11(GLFW_PLATFORM_ERROR, x_error, "X11: Failed to get window position");

    if (xpos) *xpos = x;
    if (ypos) *ypos = y;
}

void
_glfwPlatformSetWindowPos(_GLFWwindow *window, int xpos, int ypos) {
    // HACK: Explicitly setting PPosition to any value causes some WMs, notably
    //       Compiz and Metacity, to honor the position of unmapped windows
    if (!_glfwPlatformWindowVisible(window)) {
        long supplied;
        XSizeHints *hints = XAllocSizeHints();

        if (XGetWMNormalHints(_glfw.x11.display, window->x11.handle, hints, &supplied)) {
            hints->flags |= PPosition;
            hints->x = hints->y = 0;

            XSetWMNormalHints(_glfw.x11.display, window->x11.handle, hints);
        }

        XFree(hints);
    }

    XMoveWindow(_glfw.x11.display, window->x11.handle, xpos, ypos);
    XFlush(_glfw.x11.display);
}

void
_glfwPlatformGetWindowSize(_GLFWwindow *window, int *width, int *height) {
    XWindowAttributes attribs;
    XGetWindowAttributes(_glfw.x11.display, window->x11.handle, &attribs);

    if (width) *width = attribs.width;
    if (height) *height = attribs.height;
}

void
_glfwPlatformSetWindowSize(_GLFWwindow *window, int width, int height) {
    if (window->monitor) {
        if (window->monitor->window == window) acquireMonitor(window);
    } else {
        if (!window->resizable) updateNormalHints(window, width, height);

        XResizeWindow(_glfw.x11.display, window->x11.handle, width, height);
    }

    XFlush(_glfw.x11.display);
}

void
_glfwPlatformSetWindowSizeLimits(_GLFWwindow *window, int minwidth UNUSED, int minheight UNUSED, int maxwidth UNUSED, int maxheight UNUSED) {
    int width, height;
    _glfwPlatformGetWindowSize(window, &width, &height);
    updateNormalHints(window, width, height);
    XFlush(_glfw.x11.display);
}

void
_glfwPlatformSetWindowAspectRatio(_GLFWwindow *window, int numer UNUSED, int denom UNUSED) {
    int width, height;
    _glfwPlatformGetWindowSize(window, &width, &height);
    updateNormalHints(window, width, height);
    XFlush(_glfw.x11.display);
}

void
_glfwPlatformSetWindowSizeIncrements(_GLFWwindow *window, int widthincr UNUSED, int heightincr UNUSED) {
    int width, height;
    _glfwPlatformGetWindowSize(window, &width, &height);
    updateNormalHints(window, width, height);
    XFlush(_glfw.x11.display);
}

void
_glfwPlatformGetFramebufferSize(_GLFWwindow *window, int *width, int *height) {
    _glfwPlatformGetWindowSize(window, width, height);
}

void
_glfwPlatformGetWindowFrameSize(_GLFWwindow *window, int *left, int *top, int *right, int *bottom) {
    long *extents = NULL;

    if (window->monitor || !window->decorated) return;

    if (_glfw.x11.NET_FRAME_EXTENTS == None) return;

    if (!_glfwPlatformWindowVisible(window) && _glfw.x11.NET_REQUEST_FRAME_EXTENTS) {
        XEvent event;

        // Ensure _NET_FRAME_EXTENTS is set, allowing glfwGetWindowFrameSize to
        // function before the window is mapped
        sendEventToWM(window, _glfw.x11.NET_REQUEST_FRAME_EXTENTS, 0, 0, 0, 0, 0);

        // HACK: Use a timeout because earlier versions of some window managers
        //       (at least Unity, Fluxbox and Xfwm) failed to send the reply
        //       They have been fixed but broken versions are still in the wild
        //       If you are affected by this and your window manager is NOT
        //       listed above, PLEASE report it to their and our issue trackers
        while (!XCheckIfEvent(_glfw.x11.display, &event, isFrameExtentsEvent, (XPointer)window)) {
            if (!waitForX11Event(ms_to_monotonic_t(500ll))) {
                _glfwInputError(
                    GLFW_PLATFORM_ERROR, "X11: The window manager has a broken _NET_REQUEST_FRAME_EXTENTS implementation; please report this issue");
                return;
            }
        }
    }

    if (_glfwGetWindowPropertyX11(window->x11.handle, _glfw.x11.NET_FRAME_EXTENTS, XA_CARDINAL, (unsigned char **)&extents) == 4) {
        if (left) *left = extents[0];
        if (top) *top = extents[2];
        if (right) *right = extents[1];
        if (bottom) *bottom = extents[3];
    }

    if (extents) XFree(extents);
}

void
_glfwPlatformGetWindowContentScale(_GLFWwindow *window UNUSED, float *xscale, float *yscale) {
    if (xscale) *xscale = _glfw.x11.contentScaleX;
    if (yscale) *yscale = _glfw.x11.contentScaleY;
}

monotonic_t
_glfwPlatformGetDoubleClickInterval(_GLFWwindow *window UNUSED) {
    return ms_to_monotonic_t(500ll);
}

void
_glfwPlatformGetKeyboardRepeatDelay(monotonic_t *delay, monotonic_t *interval) {
    XkbDescPtr xkb = XkbAllocKeyboard();
    if (xkb) {
        if (XkbGetControls(_glfw.x11.display, XkbRepeatKeysMask, xkb) == Success) {
            if (delay) *delay = ms_to_monotonic_t(xkb->ctrls->repeat_delay);
            if (interval) *interval = ms_to_monotonic_t(xkb->ctrls->repeat_interval);
        }
        XkbFreeKeyboard(xkb, 0, True);
    }
}

void
_glfwPlatformIconifyWindow(_GLFWwindow *window) {
    XIconifyWindow(_glfw.x11.display, window->x11.handle, _glfw.x11.screen);
    XFlush(_glfw.x11.display);
}

void
_glfwPlatformRestoreWindow(_GLFWwindow *window) {
    if (_glfwPlatformWindowIconified(window)) {
        XMapWindow(_glfw.x11.display, window->x11.handle);
        waitForVisibilityNotify(window);
    } else if (_glfwPlatformWindowVisible(window)) {
        if (_glfw.x11.NET_WM_STATE && _glfw.x11.NET_WM_STATE_MAXIMIZED_VERT && _glfw.x11.NET_WM_STATE_MAXIMIZED_HORZ) {
            sendEventToWM(
                window, _glfw.x11.NET_WM_STATE, _NET_WM_STATE_REMOVE, _glfw.x11.NET_WM_STATE_MAXIMIZED_VERT, _glfw.x11.NET_WM_STATE_MAXIMIZED_HORZ, 1, 0);
        }
    }

    XFlush(_glfw.x11.display);
}

void
_glfwPlatformMaximizeWindow(_GLFWwindow *window) {
    if (!_glfw.x11.NET_WM_STATE || !_glfw.x11.NET_WM_STATE_MAXIMIZED_VERT || !_glfw.x11.NET_WM_STATE_MAXIMIZED_HORZ) { return; }

    if (_glfwPlatformWindowVisible(window)) {
        sendEventToWM(window, _glfw.x11.NET_WM_STATE, _NET_WM_STATE_ADD, _glfw.x11.NET_WM_STATE_MAXIMIZED_VERT, _glfw.x11.NET_WM_STATE_MAXIMIZED_HORZ, 1, 0);
    } else {
        Atom *states = NULL;
        unsigned long count = _glfwGetWindowPropertyX11(window->x11.handle, _glfw.x11.NET_WM_STATE, XA_ATOM, (unsigned char **)&states);

        // NOTE: We don't check for failure as this property may not exist yet
        //       and that's fine (and we'll create it implicitly with append)

        Atom missing[2] = {_glfw.x11.NET_WM_STATE_MAXIMIZED_VERT, _glfw.x11.NET_WM_STATE_MAXIMIZED_HORZ};
        unsigned long missingCount = 2;

        for (unsigned long i = 0; i < count; i++) {
            for (unsigned long j = 0; j < missingCount; j++) {
                if (states[i] == missing[j]) {
                    missing[j] = missing[missingCount - 1];
                    missingCount--;
                }
            }
        }

        if (states) XFree(states);

        if (!missingCount) return;

        XChangeProperty(_glfw.x11.display, window->x11.handle, _glfw.x11.NET_WM_STATE, XA_ATOM, 32, PropModeAppend, (unsigned char *)missing, missingCount);
    }

    XFlush(_glfw.x11.display);
}

void
_glfwPlatformShowWindow(_GLFWwindow *window, bool move_to_active_screen UNUSED) {
    if (_glfwPlatformWindowVisible(window)) return;

    if (window->x11.layer_shell.is_active) {
        WindowGeometry wg = calculate_layer_geometry(window);
        // Re-apply WM hints before mapping because some window managers (e.g.
        // kwin_x11) clear _NET_WM_STATE when a window is unmapped/withdrawn,
        // causing _NET_WM_STATE_ABOVE, _NET_WM_STATE_SKIP_TASKBAR and other
        // states to be lost on the next map.
        update_wm_hints(window, &wg, NULL);
        XMapWindow(_glfw.x11.display, window->x11.handle);
        // without this floating window position is incorrect on KDE
        _glfwPlatformSetWindowPos(window, wg.x, wg.y);
    } else {
        XMapWindow(_glfw.x11.display, window->x11.handle);
    }
    waitForVisibilityNotify(window);
}

void
_glfwPlatformHideWindow(_GLFWwindow *window) {
    XUnmapWindow(_glfw.x11.display, window->x11.handle);
    XFlush(_glfw.x11.display);
}

void
_glfwPlatformSetWindowAttention(_GLFWwindow *window, bool requested) {
    if (!_glfw.x11.NET_WM_STATE || !_glfw.x11.NET_WM_STATE_DEMANDS_ATTENTION) return;

    sendEventToWM(window, _glfw.x11.NET_WM_STATE, requested ? _NET_WM_STATE_ADD : _NET_WM_STATE_REMOVE, _glfw.x11.NET_WM_STATE_DEMANDS_ATTENTION, 0, 1, 0);
}

int
_glfwPlatformWindowBell(_GLFWwindow *window) {
    return XkbBell(_glfw.x11.display, window->x11.handle, 100, (Atom)0) ? true : false;
}

void
_glfwPlatformFocusWindow(_GLFWwindow *window) {
    if (_glfw.x11.NET_ACTIVE_WINDOW) sendEventToWM(window, _glfw.x11.NET_ACTIVE_WINDOW, 1, 0, 0, 0, 0);
    else if (_glfwPlatformWindowVisible(window)) {
        XRaiseWindow(_glfw.x11.display, window->x11.handle);
        XSetInputFocus(_glfw.x11.display, window->x11.handle, RevertToParent, CurrentTime);
    }

    XFlush(_glfw.x11.display);
}

void
_glfwPlatformSetWindowMonitor(_GLFWwindow *window, _GLFWmonitor *monitor, int xpos, int ypos, int width, int height, int refreshRate UNUSED) {
    if (window->monitor == monitor) {
        if (monitor) {
            if (monitor->window == window) acquireMonitor(window);
        } else {
            if (!window->resizable) updateNormalHints(window, width, height);

            XMoveResizeWindow(_glfw.x11.display, window->x11.handle, xpos, ypos, width, height);
        }

        XFlush(_glfw.x11.display);
        return;
    }

    if (window->monitor) releaseMonitor(window);

    _glfwInputWindowMonitor(window, monitor);
    updateNormalHints(window, width, height);

    if (window->monitor) {
        if (!_glfwPlatformWindowVisible(window)) {
            XMapRaised(_glfw.x11.display, window->x11.handle);
            waitForVisibilityNotify(window);
        }

        updateWindowMode(window);
        acquireMonitor(window);
    } else {
        updateWindowMode(window);
        XMoveResizeWindow(_glfw.x11.display, window->x11.handle, xpos, ypos, width, height);
    }

    XFlush(_glfw.x11.display);
}

int
_glfwPlatformWindowFocused(_GLFWwindow *window) {
    Window focused;
    int state;

    XGetInputFocus(_glfw.x11.display, &focused, &state);
    return window->x11.handle == focused;
}

int
_glfwPlatformWindowOccluded(_GLFWwindow *window UNUSED) {
    return false;
}

int
_glfwPlatformWindowIconified(_GLFWwindow *window) {
    return getWindowState(window) == IconicState;
}

int
_glfwPlatformWindowVisible(_GLFWwindow *window) {
    XWindowAttributes wa;
    XGetWindowAttributes(_glfw.x11.display, window->x11.handle, &wa);
    return wa.map_state == IsViewable;
}

int
_glfwPlatformWindowMaximized(_GLFWwindow *window) {
    Atom *states;
    unsigned long i;
    bool maximized = false;

    if (!_glfw.x11.NET_WM_STATE || !_glfw.x11.NET_WM_STATE_MAXIMIZED_VERT || !_glfw.x11.NET_WM_STATE_MAXIMIZED_HORZ) { return maximized; }

    const unsigned long count = _glfwGetWindowPropertyX11(window->x11.handle, _glfw.x11.NET_WM_STATE, XA_ATOM, (unsigned char **)&states);

    for (i = 0; i < count; i++) {
        if (states[i] == _glfw.x11.NET_WM_STATE_MAXIMIZED_VERT || states[i] == _glfw.x11.NET_WM_STATE_MAXIMIZED_HORZ) {
            maximized = true;
            break;
        }
    }

    if (states) XFree(states);

    return maximized;
}

int
_glfwPlatformWindowHovered(_GLFWwindow *window) {
    Window w = _glfw.x11.root;
    while (w) {
        Window root;
        int rootX, rootY, childX, childY;
        unsigned int mask;

        // The child window found in the previous iteration may have been
        // destroyed in the meantime
        _glfwPushErrorTrapX11();
        const Bool result = XQueryPointer(_glfw.x11.display, w, &root, &w, &rootX, &rootY, &childX, &childY, &mask);
        const int x_error = _glfwPopErrorTrapX11();

        if (x_error == BadWindow) w = _glfw.x11.root;
        else if (!result) return false;
        else if (w == window->x11.handle) return true;
    }

    return false;
}

int
_glfwPlatformFramebufferTransparent(_GLFWwindow *window) {
    if (!window->x11.transparent) return false;

    return XGetSelectionOwner(_glfw.x11.display, _glfw.x11.NET_WM_CM_Sx) != None;
}

void
_glfwPlatformSetWindowResizable(_GLFWwindow *window, bool enabled UNUSED) {
    int width, height;
    _glfwPlatformGetWindowSize(window, &width, &height);
    updateNormalHints(window, width, height);
}

void
_glfwPlatformSetWindowDecorated(_GLFWwindow *window, bool enabled) {
    struct {
        unsigned long flags;
        unsigned long functions;
        unsigned long decorations;
        long input_mode;
        unsigned long status;
    } hints = {0};

    hints.flags = MWM_HINTS_DECORATIONS;
    hints.decorations = enabled ? MWM_DECOR_ALL : 0;

    XChangeProperty(
        _glfw.x11.display,
        window->x11.handle,
        _glfw.x11.MOTIF_WM_HINTS,
        _glfw.x11.MOTIF_WM_HINTS,
        32,
        PropModeReplace,
        (unsigned char *)&hints,
        sizeof(hints) / sizeof(long));
}

void
_glfwPlatformSetWindowFloating(_GLFWwindow *window, bool enabled) {
    if (!_glfw.x11.NET_WM_STATE || !_glfw.x11.NET_WM_STATE_ABOVE) return;

    if (_glfwPlatformWindowVisible(window)) {
        const long action = enabled ? _NET_WM_STATE_ADD : _NET_WM_STATE_REMOVE;
        sendEventToWM(window, _glfw.x11.NET_WM_STATE, action, _glfw.x11.NET_WM_STATE_ABOVE, 0, 1, 0);
    } else {
        Atom *states = NULL;
        unsigned long i, count;

        count = _glfwGetWindowPropertyX11(window->x11.handle, _glfw.x11.NET_WM_STATE, XA_ATOM, (unsigned char **)&states);

        // NOTE: We don't check for failure as this property may not exist yet
        //       and that's fine (and we'll create it implicitly with append)

        if (enabled) {
            for (i = 0; i < count; i++) {
                if (states[i] == _glfw.x11.NET_WM_STATE_ABOVE) break;
            }

            if (i < count) return;

            XChangeProperty(
                _glfw.x11.display, window->x11.handle, _glfw.x11.NET_WM_STATE, XA_ATOM, 32, PropModeAppend, (unsigned char *)&_glfw.x11.NET_WM_STATE_ABOVE, 1);
        } else if (states) {
            for (i = 0; i < count; i++) {
                if (states[i] == _glfw.x11.NET_WM_STATE_ABOVE) break;
            }

            if (i == count) return;

            states[i] = states[count - 1];
            count--;

            XChangeProperty(_glfw.x11.display, window->x11.handle, _glfw.x11.NET_WM_STATE, XA_ATOM, 32, PropModeReplace, (unsigned char *)states, count);
        }

        if (states) XFree(states);
    }

    XFlush(_glfw.x11.display);
}

void
_glfwPlatformSetWindowMousePassthrough(_GLFWwindow *window, bool enabled) {
    if (!_glfw.x11.xshape.available) return;

    if (enabled) {
        Region region = XCreateRegion();
        XShapeCombineRegion(_glfw.x11.display, window->x11.handle, ShapeInput, 0, 0, region, ShapeSet);
        XDestroyRegion(region);
    } else {
        XShapeCombineMask(_glfw.x11.display, window->x11.handle, ShapeInput, 0, 0, None, ShapeSet);
    }
}

float
_glfwPlatformGetWindowOpacity(_GLFWwindow *window) {
    float opacity = 1.f;

    if (XGetSelectionOwner(_glfw.x11.display, _glfw.x11.NET_WM_CM_Sx)) {
        CARD32 *value = NULL;

        if (_glfwGetWindowPropertyX11(window->x11.handle, _glfw.x11.NET_WM_WINDOW_OPACITY, XA_CARDINAL, (unsigned char **)&value)) {
            opacity = (float)(*value / (double)0xffffffffu);
        }

        if (value) XFree(value);
    }

    return opacity;
}

void
_glfwPlatformSetWindowOpacity(_GLFWwindow *window, float opacity) {
    const CARD32 value = (CARD32)(0xffffffffu * (double)opacity);
    XChangeProperty(_glfw.x11.display, window->x11.handle, _glfw.x11.NET_WM_WINDOW_OPACITY, XA_CARDINAL, 32, PropModeReplace, (unsigned char *)&value, 1);
}

static unsigned
dispatch_x11_queued_events(int num_events) {
    unsigned dispatched = num_events > 0 ? num_events : 0;
    while (num_events-- > 0) {
        XEvent event;
        XNextEvent(_glfw.x11.display, &event);
        processEvent(&event);
    }
    return dispatched;
}

static unsigned
_glfwDispatchX11Events(void) {
    _GLFWwindow *window;
    unsigned dispatched = 0;

#if defined(__linux__)
    if (_glfw.joysticksInitialized) _glfwDetectJoystickConnectionLinux();
#endif
    // Events may have been read from the X connection since the last dispatch, for example, during rendering
    dispatched += dispatchPresentEvents();
    dispatched += dispatch_x11_queued_events(XEventsQueued(_glfw.x11.display, QueuedAfterFlush));

    window = _glfw.x11.disabledCursorWindow;
    if (window) {
        int width, height;
        _glfwPlatformGetWindowSize(window, &width, &height);

        // NOTE: Re-center the cursor only if it has moved since the last call,
        //       to avoid breaking glfwWaitEvents with MotionNotify
        if (window->x11.lastCursorPosX != width / 2 || window->x11.lastCursorPosY != height / 2) {
            _glfwPlatformSetCursorPos(window, width / 2.f, height / 2.f);
        }
    }

    XFlush(_glfw.x11.display);
    // XFlush can cause events to be queued, we don't use QueuedAfterFlush here
    // as something might have inserted events into the queue, but we want to guarantee
    // a flush.
    dispatched += dispatch_x11_queued_events(XEventsQueued(_glfw.x11.display, QueuedAlready));
    dispatched += dispatchPresentEvents();
    return dispatched;
}

void
_glfwPlatformSetRawMouseMotion(_GLFWwindow *window, bool enabled) {
    if (!_glfw.x11.xi.available) return;

    if (_glfw.x11.disabledCursorWindow != window) return;

    if (enabled) enableRawMouseMotion(window);
    else disableRawMouseMotion(window);
}

bool
_glfwPlatformRawMouseMotionSupported(void) {
    return _glfw.x11.xi.available;
}

void
_glfwPlatformPollEvents(void) {
    _glfwDispatchX11Events();
    handleEvents(0);
}

void
_glfwPlatformWaitEvents(void) {
    monotonic_t timeout = _glfwDispatchX11Events() ? 0 : -1;
    handleEvents(timeout);
}

void
_glfwPlatformWaitEventsTimeout(monotonic_t timeout) {
    if (_glfwDispatchX11Events()) timeout = 0;
    handleEvents(timeout);
}

void
_glfwPlatformPostEmptyEvent(void) {
    wakeupEventLoop(&_glfw.x11.eventLoopData);
}

void
_glfwPlatformGetCursorPos(_GLFWwindow *window, double *xpos, double *ypos) {
    Window root, child;
    int rootX = 0, rootY = 0, childX = 0, childY = 0;
    unsigned int mask;

    XQueryPointer(_glfw.x11.display, window->x11.handle, &root, &child, &rootX, &rootY, &childX, &childY, &mask);

    if (xpos) *xpos = childX;
    if (ypos) *ypos = childY;
}

void
_glfwPlatformSetCursorPos(_GLFWwindow *window, double x, double y) {
    // Store the new position so it can be recognized later
    window->x11.warpCursorPosX = (int)x;
    window->x11.warpCursorPosY = (int)y;

    XWarpPointer(_glfw.x11.display, None, window->x11.handle, 0, 0, 0, 0, (int)x, (int)y);
    XFlush(_glfw.x11.display);
}

void
_glfwPlatformSetCursorMode(_GLFWwindow *window, int mode) {
    if (mode == GLFW_CURSOR_DISABLED) {
        if (_glfwPlatformWindowFocused(window)) disableCursor(window);
    } else if (_glfw.x11.disabledCursorWindow == window) enableCursor(window);
    else updateCursorImage(window);

    XFlush(_glfw.x11.display);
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
    cursor->x11.handle = _glfwCreateCursorX11(image, xhot, yhot);
    if (!cursor->x11.handle) return false;

    return true;
}

static int
set_cursor_from_font(_GLFWcursor *cursor, int native) {
    cursor->x11.handle = XCreateFontCursor(_glfw.x11.display, native);
    if (!cursor->x11.handle) {
        _glfwInputError(GLFW_PLATFORM_ERROR, "X11: Failed to create standard cursor");
        return false;
    }
    return true;
}

static bool
try_cursor_names(_GLFWcursor *cursor, int arg_count, ...) {
    va_list ap;
    va_start(ap, arg_count);
    const char *first_name = "";
    for (int i = 0; i < arg_count; i++) {
        const char *name = va_arg(ap, const char *);
        first_name = name;
        cursor->x11.handle = XcursorLibraryLoadCursor(_glfw.x11.display, name);
        if (cursor->x11.handle) break;
    }
    va_end(ap);
    if (!cursor->x11.handle) {
        _glfwInputError(GLFW_PLATFORM_ERROR, "X11: Failed to load standard cursor: %s with %d aliases via Xcursor library", first_name, arg_count);
        return false;
    }
    return true;
}


int
_glfwPlatformCreateStandardCursor(_GLFWcursor *cursor, GLFWCursorShape shape) {
    switch (shape) {
        /* start glfw to xc mapping (auto generated by gen-key-constants.py do not edit) */
        case GLFW_DEFAULT_CURSOR: return set_cursor_from_font(cursor, XC_left_ptr);
        case GLFW_TEXT_CURSOR: return set_cursor_from_font(cursor, XC_xterm);
        case GLFW_POINTER_CURSOR: return set_cursor_from_font(cursor, XC_hand2);
        case GLFW_HELP_CURSOR: return set_cursor_from_font(cursor, XC_question_arrow);
        case GLFW_WAIT_CURSOR: return set_cursor_from_font(cursor, XC_clock);
        case GLFW_PROGRESS_CURSOR: return try_cursor_names(cursor, 3, "progress", "half-busy", "left_ptr_watch");
        case GLFW_CROSSHAIR_CURSOR: return set_cursor_from_font(cursor, XC_tcross);
        case GLFW_CELL_CURSOR: return set_cursor_from_font(cursor, XC_plus);
        case GLFW_VERTICAL_TEXT_CURSOR: return try_cursor_names(cursor, 1, "vertical-text");
        case GLFW_MOVE_CURSOR: return set_cursor_from_font(cursor, XC_fleur);
        case GLFW_E_RESIZE_CURSOR: return set_cursor_from_font(cursor, XC_right_side);
        case GLFW_NE_RESIZE_CURSOR: return set_cursor_from_font(cursor, XC_top_right_corner);
        case GLFW_NW_RESIZE_CURSOR: return set_cursor_from_font(cursor, XC_top_left_corner);
        case GLFW_N_RESIZE_CURSOR: return set_cursor_from_font(cursor, XC_top_side);
        case GLFW_SE_RESIZE_CURSOR: return set_cursor_from_font(cursor, XC_bottom_right_corner);
        case GLFW_SW_RESIZE_CURSOR: return set_cursor_from_font(cursor, XC_bottom_left_corner);
        case GLFW_S_RESIZE_CURSOR: return set_cursor_from_font(cursor, XC_bottom_side);
        case GLFW_W_RESIZE_CURSOR: return set_cursor_from_font(cursor, XC_left_side);
        case GLFW_EW_RESIZE_CURSOR: return set_cursor_from_font(cursor, XC_sb_h_double_arrow);
        case GLFW_NS_RESIZE_CURSOR: return set_cursor_from_font(cursor, XC_sb_v_double_arrow);
        case GLFW_NESW_RESIZE_CURSOR: return try_cursor_names(cursor, 3, "nesw-resize", "size_bdiag", "size-bdiag");
        case GLFW_NWSE_RESIZE_CURSOR: return try_cursor_names(cursor, 3, "nwse-resize", "size_fdiag", "size-fdiag");
        case GLFW_ZOOM_IN_CURSOR: return try_cursor_names(cursor, 2, "zoom-in", "zoom_in");
        case GLFW_ZOOM_OUT_CURSOR: return try_cursor_names(cursor, 2, "zoom-out", "zoom_out");
        case GLFW_ALIAS_CURSOR: return try_cursor_names(cursor, 1, "dnd-link");
        case GLFW_COPY_CURSOR: return try_cursor_names(cursor, 1, "dnd-copy");
        case GLFW_NOT_ALLOWED_CURSOR: return try_cursor_names(cursor, 3, "not-allowed", "forbidden", "crossed_circle");
        case GLFW_NO_DROP_CURSOR: return try_cursor_names(cursor, 2, "no-drop", "dnd-no-drop");
        case GLFW_GRAB_CURSOR: return set_cursor_from_font(cursor, XC_hand1);
        case GLFW_GRABBING_CURSOR:
            return try_cursor_names(cursor, 3, "grabbing", "closedhand", "dnd-none");
            /* end glfw to xc mapping */
        case GLFW_INVALID_CURSOR: return false;
    }
    return false;
}

void
_glfwPlatformDestroyCursor(_GLFWcursor *cursor) {
    if (cursor->x11.handle) XFreeCursor(_glfw.x11.display, cursor->x11.handle);
}

void
_glfwPlatformSetCursor(_GLFWwindow *window, _GLFWcursor *cursor UNUSED) {
    if (window->cursorMode == GLFW_CURSOR_NORMAL) {
        updateCursorImage(window);
        XFlush(_glfw.x11.display);
    }
}

static MimeAtom
atom_for_mime(const char *mime) {
    for (size_t i = 0; i < _glfw.x11.mime_atoms.sz; i++) {
        MimeAtom ma = _glfw.x11.mime_atoms.array[i];
        if (strcmp(ma.mime, mime) == 0) { return ma; }
    }
    MimeAtom ma = {.mime = _glfw_strdup(mime), .atom = XInternAtom(_glfw.x11.display, mime, 0)};
    if (_glfw.x11.mime_atoms.capacity < _glfw.x11.mime_atoms.sz + 1) {
        _glfw.x11.mime_atoms.capacity += 32;
        _glfw.x11.mime_atoms.array = realloc(_glfw.x11.mime_atoms.array, _glfw.x11.mime_atoms.capacity * sizeof(_glfw.x11.mime_atoms.array[0]));
    }
    _glfw.x11.mime_atoms.array[_glfw.x11.mime_atoms.sz++] = ma;
    return ma;
}

void
_glfwPlatformSetClipboard(GLFWClipboardType t) {
    Atom which = None;
    _GLFWClipboardData *cd = NULL;
    AtomArray *aa = NULL;
    switch (t) {
        case GLFW_CLIPBOARD:
            which = _glfw.x11.CLIPBOARD;
            cd = &_glfw.clipboard;
            aa = &_glfw.x11.clipboard_atoms;
            break;
        case GLFW_PRIMARY_SELECTION:
            which = _glfw.x11.PRIMARY;
            cd = &_glfw.primary;
            aa = &_glfw.x11.primary_atoms;
            break;
    }
    XSetSelectionOwner(_glfw.x11.display, which, _glfw.x11.helperWindowHandle, CurrentTime);
    if (XGetSelectionOwner(_glfw.x11.display, which) != _glfw.x11.helperWindowHandle) {
        _glfwInputError(GLFW_PLATFORM_ERROR, "X11: Failed to become owner of clipboard selection");
    }
    if (aa->capacity < cd->num_mime_types + 32) {
        aa->capacity = cd->num_mime_types + 32;
        aa->array = reallocarray(aa->array, aa->capacity, sizeof(aa->array[0]));
    }
    aa->sz = 0;
    for (size_t i = 0; i < cd->num_mime_types; i++) {
        MimeAtom *a = aa->array + aa->sz++;
        *a = atom_for_mime(cd->mime_types[i]);
        if (strcmp(cd->mime_types[i], "text/plain") == 0) {
            a = aa->array + aa->sz++;
            a->atom = _glfw.x11.UTF8_STRING;
            a->mime = "text/plain";
        }
    }
}

typedef struct chunked_writer {
    char *buf;
    size_t sz, cap;
    bool is_self_offer;
} chunked_writer;

static bool
write_chunk(void *object, const char *data, size_t sz) {
    chunked_writer *cw = object;
    if (data) {
        if (cw->cap < cw->sz + sz) {
            cw->cap = MAX(cw->cap * 2, cw->sz + 8 * sz);
            char *new_buf = realloc(cw->buf, cw->cap * sizeof(cw->buf[0]));
            if (!new_buf) return false;
            cw->buf = new_buf;
        }
        memcpy(cw->buf + cw->sz, data, sz);
        cw->sz += sz;
    } else if (sz == 1) cw->is_self_offer = true;
    return true;
}

static void
get_available_mime_types(Atom which_clipboard, GLFWclipboardwritedatafun write_data, void *object) {
    chunked_writer cw = {0};
    getSelectionString(which_clipboard, &_glfw.x11.TARGETS, 1, write_chunk, &cw, false);
    if (cw.is_self_offer) {
        write_data(object, NULL, 1);
        return;
    }
    size_t count = 0;
    bool ok = true;
    if (cw.buf) {
        Atom *atoms = (Atom *)cw.buf;
        count = cw.sz / sizeof(Atom);
        char **names = calloc(count, sizeof(char *));
        get_atom_names(atoms, count, names);
        for (size_t i = 0; i < count; i++) {
            if (strchr(names[i], '/')) {
                if (ok) ok = write_data(object, names[i], strlen(names[i]));
            } else {
                if (atoms[i] == _glfw.x11.UTF8_STRING || atoms[i] == XA_STRING) {
                    if (ok) ok = write_data(object, "text/plain", strlen("text/plain"));
                }
            }
            XFree(names[i]);
        }
        free(cw.buf);
        free(names);
    }
}

void
_glfwPlatformGetClipboard(GLFWClipboardType clipboard_type, const char *mime_type, GLFWclipboardwritedatafun write_data, void *object) {
    Atom atoms[4], which = clipboard_type == GLFW_PRIMARY_SELECTION ? _glfw.x11.PRIMARY : _glfw.x11.CLIPBOARD;
    if (mime_type == NULL) {
        get_available_mime_types(which, write_data, object);
        return;
    }
    size_t count = 0;
    if (strcmp(mime_type, "text/plain") == 0) {
        // UTF8_STRING is what xclip uses by default, and there are people out there that expect to be able to paste from it with a single read operation. See
        // https://github.com/kovidgoyal/kitty/issues/5842 Also ancient versions of GNOME use DOS line endings even for text/plain;charset=utf-8. See
        // https://github.com/kovidgoyal/kitty/issues/5528#issuecomment-1325348218
        atoms[count++] = _glfw.x11.UTF8_STRING;
        // we need to do this because GTK/GNOME is moronic they convert text/plain to DOS line endings, see
        // https://gitlab.gnome.org/GNOME/gtk/-/issues/2307
        atoms[count++] = atom_for_mime("text/plain;charset=utf-8").atom;
        atoms[count++] = atom_for_mime("text/plain").atom;
        atoms[count++] = XA_STRING;
    } else {
        atoms[count++] = atom_for_mime(mime_type).atom;
    }
    getSelectionString(which, atoms, count, write_data, object, true);
}

void
_glfwPlatformWindowContentsPresented(_GLFWwindow *window UNUSED) {}

void
_glfwPlatformGetRequiredInstanceExtensions(char **extensions) {
    if (!_glfw.vk.KHR_surface) return;

    if (!_glfw.vk.KHR_xcb_surface) {
        if (!_glfw.vk.KHR_xlib_surface) return;
    }

    extensions[0] = "VK_KHR_surface";

    // NOTE: VK_KHR_xcb_surface is preferred due to some early ICDs exposing but
    //       not correctly implementing VK_KHR_xlib_surface
    if (_glfw.vk.KHR_xcb_surface) extensions[1] = "VK_KHR_xcb_surface";
    else extensions[1] = "VK_KHR_xlib_surface";
}

int
_glfwPlatformGetPhysicalDevicePresentationSupport(VkInstance instance, VkPhysicalDevice device, uint32_t queuefamily) {
    VisualID visualID = XVisualIDFromVisual(DefaultVisual(_glfw.x11.display, _glfw.x11.screen));

    if (_glfw.vk.KHR_xcb_surface) {
        PFN_vkGetPhysicalDeviceXcbPresentationSupportKHR vkGetPhysicalDeviceXcbPresentationSupportKHR =
            (PFN_vkGetPhysicalDeviceXcbPresentationSupportKHR)vkGetInstanceProcAddr(instance, "vkGetPhysicalDeviceXcbPresentationSupportKHR");
        if (!vkGetPhysicalDeviceXcbPresentationSupportKHR) {
            _glfwInputError(GLFW_API_UNAVAILABLE, "X11: Vulkan instance missing VK_KHR_xcb_surface extension");
            return false;
        }

        xcb_connection_t *connection = XGetXCBConnection(_glfw.x11.display);
        if (!connection) {
            _glfwInputError(GLFW_PLATFORM_ERROR, "X11: Failed to retrieve XCB connection");
            return false;
        }

        return vkGetPhysicalDeviceXcbPresentationSupportKHR(device, queuefamily, connection, visualID);
    } else {
        PFN_vkGetPhysicalDeviceXlibPresentationSupportKHR vkGetPhysicalDeviceXlibPresentationSupportKHR =
            (PFN_vkGetPhysicalDeviceXlibPresentationSupportKHR)vkGetInstanceProcAddr(instance, "vkGetPhysicalDeviceXlibPresentationSupportKHR");
        if (!vkGetPhysicalDeviceXlibPresentationSupportKHR) {
            _glfwInputError(GLFW_API_UNAVAILABLE, "X11: Vulkan instance missing VK_KHR_xlib_surface extension");
            return false;
        }

        return vkGetPhysicalDeviceXlibPresentationSupportKHR(device, queuefamily, _glfw.x11.display, visualID);
    }
}

VkResult
_glfwPlatformCreateWindowSurface(VkInstance instance, _GLFWwindow *window, const VkAllocationCallbacks *allocator, VkSurfaceKHR *surface) {
    if (_glfw.vk.KHR_xcb_surface) {
        VkResult err;
        VkXcbSurfaceCreateInfoKHR sci;
        PFN_vkCreateXcbSurfaceKHR vkCreateXcbSurfaceKHR;

        xcb_connection_t *connection = XGetXCBConnection(_glfw.x11.display);
        if (!connection) {
            _glfwInputError(GLFW_PLATFORM_ERROR, "X11: Failed to retrieve XCB connection");
            return VK_ERROR_EXTENSION_NOT_PRESENT;
        }

        vkCreateXcbSurfaceKHR = (PFN_vkCreateXcbSurfaceKHR)vkGetInstanceProcAddr(instance, "vkCreateXcbSurfaceKHR");
        if (!vkCreateXcbSurfaceKHR) {
            _glfwInputError(GLFW_API_UNAVAILABLE, "X11: Vulkan instance missing VK_KHR_xcb_surface extension");
            return VK_ERROR_EXTENSION_NOT_PRESENT;
        }

        memset(&sci, 0, sizeof(sci));
        sci.sType = VK_STRUCTURE_TYPE_XCB_SURFACE_CREATE_INFO_KHR;
        sci.connection = connection;
        sci.window = window->x11.handle;

        err = vkCreateXcbSurfaceKHR(instance, &sci, allocator, surface);
        if (err) { _glfwInputError(GLFW_PLATFORM_ERROR, "X11: Failed to create Vulkan XCB surface: %s", _glfwGetVulkanResultString(err)); }

        return err;
    } else {
        VkResult err;
        VkXlibSurfaceCreateInfoKHR sci;
        PFN_vkCreateXlibSurfaceKHR vkCreateXlibSurfaceKHR;

        vkCreateXlibSurfaceKHR = (PFN_vkCreateXlibSurfaceKHR)vkGetInstanceProcAddr(instance, "vkCreateXlibSurfaceKHR");
        if (!vkCreateXlibSurfaceKHR) {
            _glfwInputError(GLFW_API_UNAVAILABLE, "X11: Vulkan instance missing VK_KHR_xlib_surface extension");
            return VK_ERROR_EXTENSION_NOT_PRESENT;
        }

        memset(&sci, 0, sizeof(sci));
        sci.sType = VK_STRUCTURE_TYPE_XLIB_SURFACE_CREATE_INFO_KHR;
        sci.dpy = _glfw.x11.display;
        sci.window = window->x11.handle;

        err = vkCreateXlibSurfaceKHR(instance, &sci, allocator, surface);
        if (err) { _glfwInputError(GLFW_PLATFORM_ERROR, "X11: Failed to create Vulkan X11 surface: %s", _glfwGetVulkanResultString(err)); }

        return err;
    }
}

void
_glfwPlatformUpdateIMEState(_GLFWwindow *w, const GLFWIMEUpdateEvent *ev) {
    glfw_xkb_update_ime_state(w, &_glfw.x11.xkb, ev);
}

int
_glfwPlatformSetWindowBlur(_GLFWwindow *window, int blur_radius) {
    if (_glfw.x11._KDE_NET_WM_BLUR_BEHIND_REGION == None) {
        _glfw.x11._KDE_NET_WM_BLUR_BEHIND_REGION = XInternAtom(_glfw.x11.display, "_KDE_NET_WM_BLUR_BEHIND_REGION", False);
    }
    if (_glfw.x11._KDE_NET_WM_BLUR_BEHIND_REGION != None) {
        uint32_t data = 0;
        if (blur_radius > 0) {
            XChangeProperty(
                _glfw.x11.display, window->x11.handle, _glfw.x11._KDE_NET_WM_BLUR_BEHIND_REGION, XA_CARDINAL, 32, PropModeReplace, (unsigned char *)&data, 1);
        } else {
            XDeleteProperty(_glfw.x11.display, window->x11.handle, _glfw.x11._KDE_NET_WM_BLUR_BEHIND_REGION);
        }
        return 1;
    }
    return 0;
}


bool
_glfwPlatformGrabKeyboard(bool grab) {
    int result;
    if (grab) {
        result = XGrabKeyboard(_glfw.x11.display, _glfw.x11.root, True, GrabModeAsync, GrabModeAsync, CurrentTime);
    } else {
        result = XUngrabKeyboard(_glfw.x11.display, CurrentTime);
    }
    return result == GrabSuccess;
}

//////////////////////////////////////////////////////////////////////////
//////                        GLFW native API                       //////
//////////////////////////////////////////////////////////////////////////

GLFWAPI Display *
glfwGetX11Display(void) {
    _GLFW_REQUIRE_INIT_OR_RETURN(NULL);
    return _glfw.x11.display;
}

GLFWAPI unsigned long
glfwGetX11Window(GLFWwindow *handle) {
    _GLFWwindow *window = (_GLFWwindow *)handle;
    assert(window != NULL);

    _GLFW_REQUIRE_INIT_OR_RETURN(None);
    return window->x11.handle;
}

GLFWAPI void
glfwX11PushErrorTrap(void) {
    _GLFW_REQUIRE_INIT();
    _glfwPushErrorTrapX11();
}

GLFWAPI int
glfwX11PopErrorTrap(void) {
    _GLFW_REQUIRE_INIT_OR_RETURN(Success);
    return _glfwPopErrorTrapX11();
}

GLFWAPI int
glfwGetNativeKeyForName(const char *keyName, bool caseSensitive) {
    return glfw_xkb_keysym_from_name(keyName, caseSensitive);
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

// The estimated interval between frames of the monitor the window is on, or zero if unknown
GLFWAPI monotonic_t
glfwX11GetFramePeriod(GLFWwindow *handle) {
    _GLFW_REQUIRE_INIT_OR_RETURN(0);
    _GLFWwindow *window = (_GLFWwindow *)handle;
    const unsigned n = window->x11.frame.num_period_samples;
    if (!n) return 0;
    monotonic_t samples[arraysz(window->x11.frame.period_samples)];
    memcpy(samples, window->x11.frame.period_samples, n * sizeof(samples[0]));
    qsort(samples, n, sizeof(samples[0]), compareMonotonic);
    return samples[n / 2];
}

GLFWAPI bool
glfwX11SupportsFrameEvents(void) {
    _GLFW_REQUIRE_INIT_OR_RETURN(false);
    return _glfw.x11.present.available;
}

// Request a callback at the next vertical blank of the monitor the window is
// on. Returns false if this is not supported, in which case the callback will
// not be called. A request supersedes any previous pending request.
GLFWAPI bool
glfwX11RequestFrameEvent(GLFWwindow *handle, unsigned long long id, void (*callback)(unsigned long long id)) {
    _GLFW_REQUIRE_INIT_OR_RETURN(false);
    _GLFWwindow *window = (_GLFWwindow *)handle;
    if (!_glfw.x11.present.available || !ensurePresentEvents(window)) return false;
    window->x11.frame.id = id;
    window->x11.frame.callback = callback;
    window->x11.frame.pending = true;
    window->x11.frame.querying = true;
    // A target MSC of zero with a divisor of zero completes immediately, reporting the current MSC
    sendNotifyMSC(window, 0);
    return true;
}

GLFWAPI int
glfwSetX11LaunchCommand(GLFWwindow *handle, char **argv, int argc) {
    _GLFW_REQUIRE_INIT_OR_RETURN(0);
    _GLFWwindow *window = (_GLFWwindow *)handle;
    return XSetCommand(_glfw.x11.display, window->x11.handle, argv, argc);
}

// Drag source {{{

// Helper function to check if a window supports XdndAware
static bool
window_supports_xdnd(Window win, int *version_out) {
    Atom actual_type;
    int actual_format;
    unsigned long count, bytes_after;
    unsigned char *data = NULL;
    bool supported = false;

    if (XGetWindowProperty(_glfw.x11.display, win, _glfw.x11.XdndAware, 0, 1, False, XA_ATOM, &actual_type, &actual_format, &count, &bytes_after, &data) ==
        Success) {
        if (actual_type == XA_ATOM && actual_format == 32 && count > 0) {
            supported = true;
            if (version_out) {
                int version = *(int *)data;
                *version_out = (version < _GLFW_XDND_VERSION) ? version : _GLFW_XDND_VERSION;
            }
        }
        if (data) XFree(data);
    }
    return supported;
}

// Find the XdndAware window at the given coordinates
static Window
find_xdnd_aware_target_unsafe(Window root, int root_x, int root_y, int *version_out) {
    Window target = None;
    Window child = root;
    Window parent = root;
    Window *children = NULL;
    unsigned int nchildren = 0;

    // Walk down the window tree to find the deepest window at these coordinates
    while (child != None) {
        target = child;
        int x, y;
        if (!XTranslateCoordinates(_glfw.x11.display, root, target, root_x, root_y, &x, &y, &child)) { break; }
        if (child == None) break;
    }

    // Walk up the tree to find an XdndAware window
    while (target != None && target != root) {
        if (window_supports_xdnd(target, version_out)) {
            // Check for XdndProxy
            Atom actual_type;
            int actual_format;
            unsigned long count, bytes_after;
            unsigned char *data = NULL;

            if (XGetWindowProperty(
                    _glfw.x11.display, target, _glfw.x11.XdndProxy, 0, 1, False, XA_WINDOW, &actual_type, &actual_format, &count, &bytes_after, &data) ==
                Success) {
                if (actual_type == XA_WINDOW && actual_format == 32 && count > 0) {
                    Window proxy = *(Window *)data;
                    XFree(data);
                    // Verify the proxy is XdndAware
                    if (window_supports_xdnd(proxy, NULL)) { return proxy; }
                } else if (data) {
                    XFree(data);
                }
            }
            return target;
        }

        // Move to parent
        Window new_parent;
        if (XQueryTree(_glfw.x11.display, target, &parent, &new_parent, &children, &nchildren)) {
            if (children) XFree(children);
            target = new_parent;
        } else {
            break;
        }
    }

    return None;
}

static Window
find_xdnd_aware_target(Window root, int root_x, int root_y, int *version_out) {
    // The windows being examined belong to other clients and may be destroyed
    // at any time. All requests used have replies, so the failures are
    // handled by checking their return values.
    _glfwPushErrorTrapX11();
    Window ans = find_xdnd_aware_target_unsafe(root, root_x, root_y, version_out);
    _glfwPopErrorTrapIgnoredX11();
    return ans;
}

// Send XdndEnter message to target window
static void
send_xdnd_enter(Window target, int version) {
    XEvent event;
    memset(&event, 0, sizeof(event));

    event.xclient.type = ClientMessage;
    event.xclient.window = target;
    event.xclient.message_type = _glfw.x11.XdndEnter;
    event.xclient.format = 32;
    event.xclient.data.l[0] = _glfw.x11.drag.source_window;
    event.xclient.data.l[1] = (version << 24);

    // If we have more than 3 types, set the type list flag
    if (_glfw.x11.drag.type_count > 3) {
        event.xclient.data.l[1] |= 1; // More than 3 types, use property
        // Set the XdndTypeList property on source window
        XChangeProperty(
            _glfw.x11.display,
            _glfw.x11.drag.source_window,
            _glfw.x11.XdndTypeList,
            XA_ATOM,
            32,
            PropModeReplace,
            (unsigned char *)_glfw.x11.drag.type_atoms,
            _glfw.x11.drag.type_count);
    } else {
        // Embed up to 3 types in the message
        for (size_t i = 0; i < _glfw.x11.drag.type_count && i < 3; i++) { event.xclient.data.l[2 + i] = _glfw.x11.drag.type_atoms[i]; }
    }

    _glfwPushErrorTrapX11();
    XSendEvent(_glfw.x11.display, target, False, NoEventMask, &event);
    if (_glfwPopErrorTrapX11() == BadWindow) _glfw.x11.drag.current_target = None;
}

// Send XdndPosition message to target window
static void
send_xdnd_position(Window target, int root_x, int root_y, Time timestamp) {
    XEvent event;
    memset(&event, 0, sizeof(event));

    event.xclient.type = ClientMessage;
    event.xclient.window = target;
    event.xclient.message_type = _glfw.x11.XdndPosition;
    event.xclient.format = 32;
    event.xclient.data.l[0] = _glfw.x11.drag.source_window;
    event.xclient.data.l[1] = 0; // Reserved
    event.xclient.data.l[2] = (root_x << 16) | root_y;
    event.xclient.data.l[3] = timestamp;
    event.xclient.data.l[4] = _glfw.x11.drag.action_atom;

    _glfwPushErrorTrapX11();
    XSendEvent(_glfw.x11.display, target, False, NoEventMask, &event);
    if (_glfwPopErrorTrapX11() == BadWindow) _glfw.x11.drag.current_target = None;
    else _glfw.x11.drag.waiting_for_status = true;
}

// Send XdndLeave message to target window
static void
send_xdnd_leave(Window target) {
    XEvent event;
    memset(&event, 0, sizeof(event));

    event.xclient.type = ClientMessage;
    event.xclient.window = target;
    event.xclient.message_type = _glfw.x11.XdndLeave;
    event.xclient.format = 32;
    event.xclient.data.l[0] = _glfw.x11.drag.source_window;

    // BadWindow on leave is benign – the target window is already gone
    send_foreign_event(target, &event);
    XFlush(_glfw.x11.display);
}

// Send XdndDrop message to target window
static void
send_xdnd_drop(Window target, Time timestamp) {
    XEvent event;
    memset(&event, 0, sizeof(event));

    event.xclient.type = ClientMessage;
    event.xclient.window = target;
    event.xclient.message_type = _glfw.x11.XdndDrop;
    event.xclient.format = 32;
    event.xclient.data.l[0] = _glfw.x11.drag.source_window;
    event.xclient.data.l[1] = 0; // Reserved
    event.xclient.data.l[2] = timestamp;

    _glfwPushErrorTrapX11();
    XSendEvent(_glfw.x11.display, target, False, NoEventMask, &event);
    if (_glfwPopErrorTrapX11() == BadWindow) {
        // Target window was destroyed; cancel the drag gracefully
        _GLFWwindow *window = _glfwWindowForId(_glfw.drag.window_id);
        if (window) {
            GLFWDragEvent ev = {.type = GLFW_DRAG_CANCELLED};
            _glfwInputDragSourceRequest(window, &ev);
        }
        _glfwFreeDragSourceData();
    }
}

// Render thumbnail pixels into _glfw.x11.drag.thumbnail_pixmap / thumbnail_gc.
// thumbnail_window must already exist. On success returns true.
static bool
render_drag_thumbnail_to_pixmap(const GLFWimage *thumbnail) {
    // Free any previous pixmap / GC
    if (_glfw.x11.drag.thumbnail_gc != None) {
        XFreeGC(_glfw.x11.display, _glfw.x11.drag.thumbnail_gc);
        _glfw.x11.drag.thumbnail_gc = None;
    }
    if (_glfw.x11.drag.thumbnail_pixmap != None) {
        XFreePixmap(_glfw.x11.display, _glfw.x11.drag.thumbnail_pixmap);
        _glfw.x11.drag.thumbnail_pixmap = None;
    }

    _glfw.x11.drag.thumbnail_pixmap = XCreatePixmap(
        _glfw.x11.display, _glfw.x11.drag.thumbnail_window, thumbnail->width, thumbnail->height, DefaultDepth(_glfw.x11.display, _glfw.x11.screen));
    if (!_glfw.x11.drag.thumbnail_pixmap) return false;

    _glfw.x11.drag.thumbnail_gc = XCreateGC(_glfw.x11.display, _glfw.x11.drag.thumbnail_pixmap, 0, NULL);
    if (!_glfw.x11.drag.thumbnail_gc) {
        XFreePixmap(_glfw.x11.display, _glfw.x11.drag.thumbnail_pixmap);
        _glfw.x11.drag.thumbnail_pixmap = None;
        return false;
    }

    Visual *visual = DefaultVisual(_glfw.x11.display, _glfw.x11.screen);
    XImage *ximage = XCreateImage(
        _glfw.x11.display, visual, DefaultDepth(_glfw.x11.display, _glfw.x11.screen), ZPixmap, 0, NULL, thumbnail->width, thumbnail->height, 32, 0);
    if (!ximage) {
        XFreeGC(_glfw.x11.display, _glfw.x11.drag.thumbnail_gc);
        XFreePixmap(_glfw.x11.display, _glfw.x11.drag.thumbnail_pixmap);
        _glfw.x11.drag.thumbnail_gc = None;
        _glfw.x11.drag.thumbnail_pixmap = None;
        return false;
    }

    int pixels_size = thumbnail->width * thumbnail->height * 4;
    unsigned char *ximage_data = malloc(pixels_size);
    if (!ximage_data) {
        XDestroyImage(ximage);
        XFreeGC(_glfw.x11.display, _glfw.x11.drag.thumbnail_gc);
        XFreePixmap(_glfw.x11.display, _glfw.x11.drag.thumbnail_pixmap);
        _glfw.x11.drag.thumbnail_gc = None;
        _glfw.x11.drag.thumbnail_pixmap = None;
        return false;
    }
    ximage->data = (char *)ximage_data;

    const unsigned char *src = thumbnail->pixels;
    for (int i = 0; i < thumbnail->width * thumbnail->height; i++) {
        unsigned char r = src[i * 4 + 0];
        unsigned char g = src[i * 4 + 1];
        unsigned char b = src[i * 4 + 2];
        unsigned char a = src[i * 4 + 3];
        if (a < 255) {
            r = (r * a) / 255;
            g = (g * a) / 255;
            b = (b * a) / 255;
        }
        unsigned long pixel;
        if (ximage->byte_order == LSBFirst) pixel = ((unsigned long)a << 24) | ((unsigned long)r << 16) | ((unsigned long)g << 8) | b;
        else pixel = ((unsigned long)b << 24) | ((unsigned long)g << 16) | ((unsigned long)r << 8) | a;
        XPutPixel(ximage, i % thumbnail->width, i / thumbnail->width, pixel);
    }

    XPutImage(_glfw.x11.display, _glfw.x11.drag.thumbnail_pixmap, _glfw.x11.drag.thumbnail_gc, ximage, 0, 0, 0, 0, thumbnail->width, thumbnail->height);
    XDestroyImage(ximage);

    XSetWindowBackgroundPixmap(_glfw.x11.display, _glfw.x11.drag.thumbnail_window, _glfw.x11.drag.thumbnail_pixmap);
    return true;
}

// Create thumbnail window for drag operation
static bool
create_drag_thumbnail(const GLFWimage *thumbnail, int x, int y) {
    if (!thumbnail || !thumbnail->pixels || thumbnail->width <= 0 || thumbnail->height <= 0) {
        return true; // No thumbnail is fine
    }

    // Create an override-redirect window for the drag icon
    XSetWindowAttributes attrs;
    attrs.override_redirect = True;
    attrs.background_pixel = 0;

    _glfw.x11.drag.thumbnail_window = XCreateWindow(
        _glfw.x11.display,
        _glfw.x11.root,
        x,
        y,
        thumbnail->width,
        thumbnail->height,
        0,              // border width
        CopyFromParent, // depth
        InputOutput,    // class
        CopyFromParent, // visual
        CWOverrideRedirect | CWBackPixel,
        &attrs);

    if (!_glfw.x11.drag.thumbnail_window) { return false; }

    if (!render_drag_thumbnail_to_pixmap(thumbnail)) {
        XDestroyWindow(_glfw.x11.display, _glfw.x11.drag.thumbnail_window);
        _glfw.x11.drag.thumbnail_window = None;
        return false;
    }

    // Map the window to make it visible
    XMapRaised(_glfw.x11.display, _glfw.x11.drag.thumbnail_window);
    XFlush(_glfw.x11.display);

    return true;
}

// Handle motion during drag
static void
handle_drag_motion(int root_x, int root_y, Time timestamp) {
    if (!_glfw.x11.drag.active) return;

    // Move thumbnail window to follow cursor
    if (_glfw.x11.drag.thumbnail_window != None) { XMoveWindow(_glfw.x11.display, _glfw.x11.drag.thumbnail_window, root_x + 10, root_y + 10); }

    int version = _GLFW_XDND_VERSION;
    Window new_target = find_xdnd_aware_target(_glfw.x11.root, root_x, root_y, &version);

    if (new_target != _glfw.x11.drag.current_target) {
        // Send leave to old target
        if (_glfw.x11.drag.current_target != None) { send_xdnd_leave(_glfw.x11.drag.current_target); }

        _glfw.x11.drag.current_target = new_target;
        _glfw.x11.drag.waiting_for_status = false;
        _glfw.x11.drag.accepted = false;

        // Send enter to new target
        if (new_target != None) {
            _glfw.x11.drag.xdnd_version = version;
            send_xdnd_enter(new_target, version);
        }
    }

    // Send position to current target
    if (_glfw.x11.drag.current_target != None && !_glfw.x11.drag.waiting_for_status) {
        send_xdnd_position(_glfw.x11.drag.current_target, root_x, root_y, timestamp);
    }
}

// Handle button release during drag (drop)
static void
handle_drag_button_release(Time timestamp) {
    if (!_glfw.x11.drag.active) return;

    if (_glfw.x11.drag.current_target != None && _glfw.x11.drag.accepted) {
        send_xdnd_drop(_glfw.x11.drag.current_target, timestamp);
    } else {
        // Drag was cancelled or not accepted
        _GLFWwindow *window = _glfwWindowForId(_glfw.drag.window_id);
        if (window) {
            GLFWDragEvent ev = {.type = GLFW_DRAG_CANCELLED};
            _glfwInputDragSourceRequest(window, &ev);
        }
        _glfwFreeDragSourceData();
    }
}

// Handle XdndStatus message from drop target
static void
handle_xdnd_status(const XClientMessageEvent *event) {
    debug_input("XdndStatus received\n");
    if (!_glfw.x11.drag.active) return;
    if (event->data.l[0] != (long)_glfw.x11.drag.current_target) return;

    _glfw.x11.drag.waiting_for_status = false;
    _glfw.x11.drag.accepted = (event->data.l[1] & 1) != 0;

    if (_glfw.x11.drag.accepted && event->data.l[4] != None) { _glfw.x11.drag.accepted_action = event->data.l[4]; }
    debug_input("XdndStatus accepted: %d action: %lu\n", _glfw.x11.drag.accepted, _glfw.x11.drag.accepted_action);
}

// Handle XdndFinished message from drop target
static void
handle_xdnd_finished(const XClientMessageEvent *event) {
    debug_input("XdndFinished received\n");
    if (!_glfw.x11.drag.active) return;
    if (event->data.l[0] != (long)_glfw.x11.drag.current_target) return;

    _GLFWwindow *window = _glfwWindowForId(_glfw.drag.window_id);
    if (window) {
        bool accepted = (event->data.l[1] & 1) != 0;
        GLFWDragOperationType action = 0;
        // Whether the action the target performed is known
        bool action_known = !accepted;

        if (accepted && event->data.l[2] != None) {
            Atom action_atom = event->data.l[2];
            action_known = true;
            if (action_atom == _glfw.x11.XdndActionCopy) {
                action = GLFW_DRAG_OPERATION_COPY;
            } else if (action_atom == _glfw.x11.XdndActionMove) {
                action = GLFW_DRAG_OPERATION_MOVE;
            } else if (action_atom == _glfw.x11.XdndActionLink) {
                action = GLFW_DRAG_OPERATION_GENERIC;
            } else action_known = false; // XdndActionAsk, XdndActionPrivate, etc.
        }

        // A target cannot move data the drag did not offer for moving
        if (action == GLFW_DRAG_OPERATION_MOVE && !(_glfw.drag.operations & (GLFW_DRAG_OPERATION_MOVE | GLFW_DRAG_OPERATION_GENERIC)))
            action = GLFW_DRAG_OPERATION_COPY;
        // Targets older than XDND version 5 do not report whether the drop
        // succeeded or the action they performed.
        GLFWDragEvent ev = {.type = GLFW_DRAG_FINSHED, .action = action, .action_confirmed = action_known && _glfw.x11.drag.xdnd_version >= 5};
        _glfwInputDragSourceRequest(window, &ev);
    }

    _glfwFreeDragSourceData();
}

// Add a pending data request
static bool
add_pending_request(const char *mime_type, Window requestor, Atom property, Atom target) {
    if (_glfw.x11.drag.pending_count >= _glfw.x11.drag.pending_capacity) {
        size_t new_capacity = _glfw.x11.drag.pending_capacity == 0 ? 8 : _glfw.x11.drag.pending_capacity * 2;
        void *new_ptr = realloc(_glfw.x11.drag.pending_requests, new_capacity * sizeof(_glfw.x11.drag.pending_requests[0]));
        if (!new_ptr) return false;
        _glfw.x11.drag.pending_requests = new_ptr;
        _glfw.x11.drag.pending_capacity = new_capacity;
    }

    size_t idx = _glfw.x11.drag.pending_count++;
    _glfw.x11.drag.pending_requests[idx].mime_type = _glfw_strdup(mime_type);
    _glfw.x11.drag.pending_requests[idx].requestor = requestor;
    _glfw.x11.drag.pending_requests[idx].property = property;
    _glfw.x11.drag.pending_requests[idx].target = target;
    _glfw.x11.drag.pending_requests[idx].inflight = true;

    return _glfw.x11.drag.pending_requests[idx].mime_type != NULL;
}

// Send drag data via XChangeProperty
static void
send_drag_data(const char *mime_type, const char *data, size_t data_sz, Window requestor, Atom property, Atom target) {
    (void)mime_type; // Parameter kept for consistency with other platforms
    if (data && data_sz > 0) {
        change_foreign_property(requestor, property, target, 8, (const unsigned char *)data, data_sz);
    } else {
        // Send empty property to indicate no data
        change_foreign_property(requestor, property, target, 8, (const unsigned char *)"", 0);
    }
}

int
_glfwPlatformStartDrag(_GLFWwindow *window, const GLFWimage *thumbnail) {
    // If a drag is already active, cancel it first
    if (_glfw.x11.drag.active) { _glfwFreeDragSourceData(); }

    // Convert MIME types to atoms
    _glfw.x11.drag.type_count = _glfw.drag.item_count;
    _glfw.x11.drag.type_atoms = calloc(_glfw.drag.item_count, sizeof(Atom));
    if (!_glfw.x11.drag.type_atoms) { return ENOMEM; }

    for (size_t i = 0; i < _glfw.drag.item_count; i++) { _glfw.x11.drag.type_atoms[i] = XInternAtom(_glfw.x11.display, _glfw.drag.items[i].mime_type, False); }

    // Determine action atom based on operations
    if (_glfw.drag.operations & GLFW_DRAG_OPERATION_COPY) {
        _glfw.x11.drag.action_atom = _glfw.x11.XdndActionCopy;
    } else if (_glfw.drag.operations & GLFW_DRAG_OPERATION_MOVE) {
        _glfw.x11.drag.action_atom = _glfw.x11.XdndActionMove;
    } else {
        _glfw.x11.drag.action_atom = _glfw.x11.XdndActionCopy;
    }

    _glfw.x11.drag.source_window = window->x11.handle;
    _glfw.x11.drag.active = true;
    _glfw.x11.drag.current_target = None;
    _glfw.x11.drag.waiting_for_status = false;
    _glfw.x11.drag.accepted = false;

    // Initialize thumbnail fields
    _glfw.x11.drag.thumbnail_window = None;
    _glfw.x11.drag.thumbnail_pixmap = None;
    _glfw.x11.drag.thumbnail_gc = None;

    // Get current cursor position for thumbnail placement
    Window root_return, child_return;
    int root_x, root_y, win_x, win_y;
    unsigned int mask_return;
    XQueryPointer(_glfw.x11.display, _glfw.x11.root, &root_return, &child_return, &root_x, &root_y, &win_x, &win_y, &mask_return);

    // Create thumbnail window if thumbnail is provided
    if (!create_drag_thumbnail(thumbnail, root_x + 10, root_y + 10)) {
        // Thumbnail creation failed, but continue with drag operation
        _glfw.x11.drag.thumbnail_window = None;
        _glfw.x11.drag.thumbnail_pixmap = None;
        _glfw.x11.drag.thumbnail_gc = None;
    }

    // Grab the pointer to track drag motion
    int result = XGrabPointer(
        _glfw.x11.display,
        window->x11.handle,
        False,
        ButtonPressMask | ButtonReleaseMask | PointerMotionMask,
        GrabModeAsync,
        GrabModeAsync,
        None,
        None,
        CurrentTime);

    if (result != GrabSuccess) {
        free(_glfw.x11.drag.type_atoms);
        _glfw.x11.drag.type_atoms = NULL;
        _glfw.x11.drag.type_count = 0;
        _glfw.x11.drag.active = false;
        // Clean up thumbnail if it was created
        if (_glfw.x11.drag.thumbnail_gc != None) {
            XFreeGC(_glfw.x11.display, _glfw.x11.drag.thumbnail_gc);
            _glfw.x11.drag.thumbnail_gc = None;
        }
        if (_glfw.x11.drag.thumbnail_pixmap != None) {
            XFreePixmap(_glfw.x11.display, _glfw.x11.drag.thumbnail_pixmap);
            _glfw.x11.drag.thumbnail_pixmap = None;
        }
        if (_glfw.x11.drag.thumbnail_window != None) {
            XDestroyWindow(_glfw.x11.display, _glfw.x11.drag.thumbnail_window);
            _glfw.x11.drag.thumbnail_window = None;
        }
        return EIO;
    }

    // Tell targets all the actions allowed, so they can pick one other than
    // the requested action, for example, move when copy is requested
    Atom allowed_actions[2];
    int num_allowed_actions = 0;
    if (_glfw.drag.operations & (GLFW_DRAG_OPERATION_COPY | GLFW_DRAG_OPERATION_GENERIC) || !(_glfw.drag.operations & GLFW_DRAG_OPERATION_MOVE))
        allowed_actions[num_allowed_actions++] = _glfw.x11.XdndActionCopy;
    if (_glfw.drag.operations & (GLFW_DRAG_OPERATION_MOVE | GLFW_DRAG_OPERATION_GENERIC)) allowed_actions[num_allowed_actions++] = _glfw.x11.XdndActionMove;
    XChangeProperty(
        _glfw.x11.display, window->x11.handle, _glfw.x11.XdndActionList, XA_ATOM, 32, PropModeReplace, (unsigned char *)allowed_actions, num_allowed_actions);

    // Set ourselves as the XdndSelection owner
    XSetSelectionOwner(_glfw.x11.display, _glfw.x11.XdndSelection, window->x11.handle, CurrentTime);

    return 0;
}

void
_glfwPlatformCancelDrag(_GLFWwindow *window UNUSED) {
    if (!_glfw.drag.window_id) return;
    _GLFWwindow *drag_win = _glfwWindowForId(_glfw.drag.window_id);
    if (drag_win) {
        GLFWDragEvent ev = {.type = GLFW_DRAG_CANCELLED};
        _glfwInputDragSourceRequest(drag_win, &ev);
    }
    _glfwFreeDragSourceData();
}

void
_glfwPlatformFreeDragSourceData(void) {
    if (_glfw.x11.drag.active) {
        // Send leave to current target
        if (_glfw.x11.drag.current_target != None) { send_xdnd_leave(_glfw.x11.drag.current_target); }

        // Ungrab the pointer
        XUngrabPointer(_glfw.x11.display, CurrentTime);
        if (_glfw.x11.drag.source_window != None) {
            _glfwPushErrorTrapX11();
            XDeleteProperty(_glfw.x11.display, _glfw.x11.drag.source_window, _glfw.x11.XdndActionList);
            (void)_glfwPopErrorTrapX11(); // the window may have been destroyed, nothing to clean up then
        }

        _glfw.x11.drag.active = false;
        _glfw.x11.drag.current_target = None;
    }

    // Clean up thumbnail resources
    if (_glfw.x11.drag.thumbnail_gc != None) {
        XFreeGC(_glfw.x11.display, _glfw.x11.drag.thumbnail_gc);
        _glfw.x11.drag.thumbnail_gc = None;
    }
    if (_glfw.x11.drag.thumbnail_pixmap != None) {
        XFreePixmap(_glfw.x11.display, _glfw.x11.drag.thumbnail_pixmap);
        _glfw.x11.drag.thumbnail_pixmap = None;
    }
    if (_glfw.x11.drag.thumbnail_window != None) {
        XDestroyWindow(_glfw.x11.display, _glfw.x11.drag.thumbnail_window);
        _glfw.x11.drag.thumbnail_window = None;
    }

    // Free type atoms
    if (_glfw.x11.drag.type_atoms) {
        free(_glfw.x11.drag.type_atoms);
        _glfw.x11.drag.type_atoms = NULL;
    }
    _glfw.x11.drag.type_count = 0;

    // Free pending requests
    if (_glfw.x11.drag.pending_requests) {
        for (size_t i = 0; i < _glfw.x11.drag.pending_count; i++) { free((void *)_glfw.x11.drag.pending_requests[i].mime_type); }
        free(_glfw.x11.drag.pending_requests);
        _glfw.x11.drag.pending_requests = NULL;
    }
    _glfw.x11.drag.pending_count = 0;
    _glfw.x11.drag.pending_capacity = 0;
}

int
_glfwPlatformChangeDragImage(const GLFWimage *thumbnail) {
    if (!_glfw.x11.drag.active) return 0;
    if (!thumbnail || !thumbnail->pixels || thumbnail->width <= 0 || thumbnail->height <= 0) return 0;

    if (_glfw.x11.drag.thumbnail_window == None) {
        // No thumbnail window yet; query cursor position and create one
        Window root_return, child_return;
        int root_x, root_y, win_x, win_y;
        unsigned int mask_return;
        XQueryPointer(_glfw.x11.display, _glfw.x11.root, &root_return, &child_return, &root_x, &root_y, &win_x, &win_y, &mask_return);
        if (!create_drag_thumbnail(thumbnail, root_x + 10, root_y + 10)) return EIO;
        return 0;
    }

    // Resize the existing window to match the new thumbnail dimensions
    XResizeWindow(_glfw.x11.display, _glfw.x11.drag.thumbnail_window, thumbnail->width, thumbnail->height);

    if (!render_drag_thumbnail_to_pixmap(thumbnail)) return EIO;

    XClearWindow(_glfw.x11.display, _glfw.x11.drag.thumbnail_window);
    XFlush(_glfw.x11.display);
    return 0;
}

int
_glfwPlatformDragDataReady(const char *mime_type, const char *data UNUSED, size_t sz UNUSED, int type UNUSED) {
    // Find the pending request for this MIME type
    for (size_t i = 0; i < _glfw.x11.drag.pending_count; i++) {
        if (_glfw.x11.drag.pending_requests[i].inflight && strcmp(_glfw.x11.drag.pending_requests[i].mime_type, mime_type) == 0) {
            // Get the drag event with data from the application
            _GLFWwindow *window = _glfwWindowForId(_glfw.drag.window_id);
            if (!window) return ENODEV;

            GLFWDragEvent ev = {.type = GLFW_DRAG_DATA_REQUEST, .mime_type = mime_type, .data = NULL, .data_sz = 0, .err_num = 0};

            _glfwInputDragSourceRequest(window, &ev);

            // The requestor may have destroyed its window in the meantime
            _glfwPushErrorTrapX11();
            send_drag_data(
                mime_type,
                ev.data,
                ev.data_sz,
                _glfw.x11.drag.pending_requests[i].requestor,
                _glfw.x11.drag.pending_requests[i].property,
                _glfw.x11.drag.pending_requests[i].target);

            // Send SelectionNotify
            XEvent reply;
            memset(&reply, 0, sizeof(reply));
            reply.xselection.type = SelectionNotify;
            reply.xselection.display = _glfw.x11.display;
            reply.xselection.requestor = _glfw.x11.drag.pending_requests[i].requestor;
            reply.xselection.selection = _glfw.x11.XdndSelection;
            reply.xselection.target = _glfw.x11.drag.pending_requests[i].target;
            reply.xselection.property = _glfw.x11.drag.pending_requests[i].property;
            reply.xselection.time = CurrentTime;

            XSendEvent(_glfw.x11.display, _glfw.x11.drag.pending_requests[i].requestor, False, NoEventMask, &reply);
            const int x_error = _glfwPopErrorTrapX11();

            _glfw.x11.drag.pending_requests[i].inflight = false;
            if (x_error != Success) {
                _glfwInputErrorX11(GLFW_PLATFORM_ERROR, x_error, "X11: Failed to deliver drag data to drop target");
                return EPIPE;
            }
            break;
        }
    }

    return 0;
}
// }}}
