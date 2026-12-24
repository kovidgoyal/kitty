/*
 * mouse.c
 * Copyright (C) 2017 Kovid Goyal <kovid at kovidgoyal.net>
 *
 * Distributed under terms of the GPL3 license.
 */

#include "state.h"
#include "screen.h"
#include "charsets.h"
#include "dnd.h"
#include <limits.h>
#include <math.h>
#include "glfw-wrapper.h"
#include "control-codes.h"

extern PyTypeObject Screen_Type;

static MouseShape mouse_cursor_shape = TEXT_POINTER;
typedef enum MouseActions { PRESS, RELEASE, DRAG, MOVE, LEAVE } MouseAction;
#define debug debug_input
#define MOUSE_MAPPING_MODS_MASK (GLFW_MOD_SHIFT | GLFW_MOD_ALT | GLFW_MOD_CONTROL | GLFW_MOD_SUPER | GLFW_MOD_HYPER | GLFW_MOD_META)
static_assert(MOUSE_MAPPING_MODS_MASK < 64, "mouse mapping modifiers must fit in a uint64_t bitmap");

static void
finish_scroll_animation(Screen *screen) {
    if (screen->callbacks != Py_None) {
        PyObject *ret = PyObject_CallMethod(screen->callbacks, "finish_scroll_animation", NULL);
        if (ret == NULL) PyErr_Print();
        else Py_DECREF(ret);
    }
}

// Encoding of mouse events {{{
#define SHIFT_INDICATOR (1 << 2)
#define ALT_INDICATOR (1 << 3)
#define CONTROL_INDICATOR (1 << 4)
#define MOTION_INDICATOR (1 << 5)
#define SCROLL_BUTTON_INDICATOR (1 << 6)
#define EXTRA_BUTTON_INDICATOR (1 << 7)
#define LEAVE_INDICATOR (1 << 8)


static unsigned int
button_map(int button) {
    switch (button) {
        case GLFW_MOUSE_BUTTON_LEFT: return 1;
        case GLFW_MOUSE_BUTTON_RIGHT: return 3;
        case GLFW_MOUSE_BUTTON_MIDDLE: return 2;
        case GLFW_MOUSE_BUTTON_4:
        case GLFW_MOUSE_BUTTON_5:
        case GLFW_MOUSE_BUTTON_6:
        case GLFW_MOUSE_BUTTON_7:
        case GLFW_MOUSE_BUTTON_8: return button + 5;
        default: return UINT_MAX;
    }
}

static unsigned int
encode_button(unsigned int button) {
    if (button >= 8 && button <= 11) {
        return (button - 8) | EXTRA_BUTTON_INDICATOR;
    } else if (button >= 4 && button <= 7) {
        return (button - 4) | SCROLL_BUTTON_INDICATOR;
    } else if (button >= 1 && button <= 3) {
        return button - 1;
    } else {
        return UINT_MAX;
    }
}

static char mouse_event_buf[256];
// The window that has grabbed the mouse because it was reported a press with
// the detailed reporting of mouse events, see report_detailed_press()
static id_type grab_window_id = 0;
// The modifiers of the press being dispatched to mouse_map, -1 if none is
static int modifiers_of_dispatched_press = -1;
// The modifiers of the press that started the selection being made with the
// mouse, -1 if not known
static int active_drag_modifiers = -1;
// The time of the mouse event being processed, on the clock of monotonic(),
// zero if there is none
static monotonic_t current_event_time = 0;
static void report_detailed_enter(Window *w, int mods);
static bool pointer_over_scrollbar(Window *w);
static void report_detailed_leave(Window *w, int mods);
static void end_grab_after_release(int mods);

static int
encode_mouse_event_impl(const MousePosition *mpos, int mouse_tracking_protocol, int button, MouseAction action, int mods) {
    unsigned int cb = encode_button(button);
    switch (action) {
        case MOVE:
            if (cb == UINT_MAX) cb = 3;
            cb += 32;
            break;
        case LEAVE:
            if (mouse_tracking_protocol != SGR_PIXEL_PROTOCOL) return 0;
            cb = LEAVE_INDICATOR | MOTION_INDICATOR;
            break;
        default:
            if (cb == UINT_MAX) return 0;
            break;
    }
    if (action == DRAG || action == MOVE) cb |= MOTION_INDICATOR;
    else if (action == RELEASE && mouse_tracking_protocol < SGR_PROTOCOL) cb = 3;
    if (mods & GLFW_MOD_SHIFT) cb |= SHIFT_INDICATOR;
    if (mods & GLFW_MOD_ALT) cb |= ALT_INDICATOR;
    if (mods & GLFW_MOD_CONTROL) cb |= CONTROL_INDICATOR;
    int x = mpos->cell_x + 1, y = mpos->cell_y + 1;
    switch (mouse_tracking_protocol) {
        case SGR_PIXEL_PROTOCOL:
            x = (int)round(mpos->global_x);
            y = (int)round(mpos->global_y);
            /* fallthrough */
        case SGR_PROTOCOL: return snprintf(mouse_event_buf, sizeof(mouse_event_buf), "<%d;%d;%d%s", cb, x, y, action == RELEASE ? "m" : "M"); break;
        case URXVT_PROTOCOL: return snprintf(mouse_event_buf, sizeof(mouse_event_buf), "%d;%d;%dM", cb + 32, x, y); break;
        case UTF8_PROTOCOL:
            mouse_event_buf[0] = 'M';
            mouse_event_buf[1] = cb + 32;
            unsigned int sz = 2;
            sz += encode_utf8(x + 32, mouse_event_buf + sz);
            sz += encode_utf8(y + 32, mouse_event_buf + sz);
            return sz;
            break;
        default:
            if (x > 223 || y > 223) return 0;
            else {
                mouse_event_buf[0] = 'M';
                mouse_event_buf[1] = cb + 32;
                mouse_event_buf[2] = x + 32;
                mouse_event_buf[3] = y + 32;
                return 4;
            }
            break;
    }
    return 0;
}

static int
encode_mouse_event(Window *w, int button, MouseAction action, int mods) {
    Screen *screen = w->render_data.screen;
    return encode_mouse_event_impl(&w->mouse_pos, screen->modes.mouse_tracking_protocol, button, action, mods);
}

static int
encode_mouse_button(Window *w, int button, MouseAction action, int mods) {
    if (button == GLFW_MOUSE_BUTTON_LEFT) {
        switch (action) {
            case PRESS:
                global_state.tracked_drag_in_window = w->id;
                global_state.tracked_drag_button = button;
                break;
            case RELEASE:
                global_state.tracked_drag_in_window = 0;
                global_state.tracked_drag_button = -1;
                break;
            default: break;
        }
    }
    return encode_mouse_event(w, button_map(button), action, mods);
}

static int
encode_mouse_scroll(Window *w, int button, int mods) {
    return encode_mouse_event(w, button, PRESS, mods);
}

// }}}

static Window *
window_for_id(id_type window_id) {
    if (global_state.callback_os_window && global_state.callback_os_window->num_tabs) {
        Tab *t = global_state.callback_os_window->tabs + global_state.callback_os_window->active_tab;
        for (unsigned int i = 0; i < t->num_windows; i++) {
            Window *w = t->windows + i;
            if (w->id == window_id) return w;
        }
    }
    return window_for_window_id(window_id);
}

static void
update_scrollbar_hover_state(Window *w, bool hovering) {
    if (!w) return;
    bool changed = w->scrollbar.is_hovering != hovering;
    w->scrollbar.is_hovering = hovering;

    if (changed && global_state.callback_os_window) {
        global_state.callback_os_window->needs_render = true;
        request_tick_callback();
    }
}

static void
set_currently_hovered_window(id_type window_id, int modifiers, bool focus_follows) {
    if (global_state.mouse_hover_in_window != window_id) {
        Window *left_window = window_for_id(global_state.mouse_hover_in_window);
        global_state.mouse_hover_in_window = window_id;
        if (left_window) {
            if (left_window->scrollbar.is_hovering) update_scrollbar_hover_state(left_window, false);
            if (left_window->render_data.screen) screen_mark_url(left_window->render_data.screen, 0, 0, 0, 0);
            if (left_window->drop.hovered) drop_left_child(left_window);
            if (left_window->render_data.screen && left_window->render_data.screen->modes.mDETAILED_MOUSE_EVENTS) {
                report_detailed_leave(left_window, modifiers);
            } else {
                int sz = encode_mouse_event(left_window, 0, LEAVE, modifiers);
                if (sz > 0) {
                    mouse_event_buf[sz] = 0;
                    write_escape_code_to_child(left_window->render_data.screen, ESC_CSI, mouse_event_buf);
                    debug("Sent mouse leave event to window: %llu currently hovering: %llu\n", left_window->id, window_id);
                }
            }
        }
        if (window_id) {
            // The scrollbar is not part of the window, the mouse enters it when moving off the scrollbar
            Window *entered_window = window_for_id(window_id);
            if (entered_window && !pointer_over_scrollbar(entered_window)) report_detailed_enter(entered_window, modifiers);
        }
        if (focus_follows && window_id && OPT(focus_follows_mouse).on_cross && global_state.callback_os_window && global_state.callback_os_window->num_tabs) {
            Tab *t = global_state.callback_os_window->tabs + global_state.callback_os_window->active_tab;
            for (unsigned i = 0; i < t->num_windows; i++) {
                if (t->windows[i].id == window_id) {
                    if (i != t->active_window) call_boss(switch_focus_to_in_active_tab, "K", window_id);
                    break;
                }
            }
        }
    }
}

// Pseudo buttons so that the scroll wheel can be mapped with mouse_map. For
// these, count is the number of wheel steps, which is always positive.
#define MOUSE_WHEEL_UP (GLFW_MOUSE_BUTTON_LAST + 1)
#define MOUSE_WHEEL_DOWN (GLFW_MOUSE_BUTTON_LAST + 2)
#define MOUSE_WHEEL_LEFT (GLFW_MOUSE_BUTTON_LAST + 3)
#define MOUSE_WHEEL_RIGHT (GLFW_MOUSE_BUTTON_LAST + 4)

static bool
dispatch_mouse_event(Window *w, int button, int count, int modifiers, bool grabbed) {
    bool handled = false;
    if (w->render_data.screen && w->render_data.screen->callbacks != Py_None) {
        const int saved_press_modifiers = modifiers_of_dispatched_press;
        if (count > 0 && button >= 0 && button <= GLFW_MOUSE_BUTTON_LAST) modifiers_of_dispatched_press = modifiers;
        PyObject *callback_ret = PyObject_CallMethod(
            w->render_data.screen->callbacks,
            "on_mouse_event",
            "{si si si sO}",
            "button",
            button,
            "repeat_count",
            count,
            "mods",
            modifiers,
            "grabbed",
            grabbed ? Py_True : Py_False);
        modifiers_of_dispatched_press = saved_press_modifiers;
        if (callback_ret == NULL) PyErr_Print();
        else {
            handled = callback_ret == Py_True;
            Py_DECREF(callback_ret);
        }
        if (OPT(debug_keyboard)) {
            const char *evname = "move";
            if (button > GLFW_MOUSE_BUTTON_LAST) evname = "press";
            else switch (count) {
                    case -3: evname = "doubleclick"; break;
                    case -2: evname = "click"; break;
                    case -1: evname = "release"; break;
                    case 1: evname = "press"; break;
                    case 2: evname = "doublepress"; break;
                    case 3: evname = "triplepress"; break;
                }
            const char *bname = "unknown";
            switch (button) {
                case GLFW_MOUSE_BUTTON_LEFT: bname = "left"; break;
                case GLFW_MOUSE_BUTTON_MIDDLE: bname = "middle"; break;
                case GLFW_MOUSE_BUTTON_RIGHT: bname = "right"; break;
                case GLFW_MOUSE_BUTTON_4: bname = "b4"; break;
                case GLFW_MOUSE_BUTTON_5: bname = "b5"; break;
                case GLFW_MOUSE_BUTTON_6: bname = "b6"; break;
                case GLFW_MOUSE_BUTTON_7: bname = "b7"; break;
                case GLFW_MOUSE_BUTTON_8: bname = "b8"; break;
                case MOUSE_WHEEL_UP: bname = "wheel_up"; break;
                case MOUSE_WHEEL_DOWN: bname = "wheel_down"; break;
                case MOUSE_WHEEL_LEFT: bname = "wheel_left"; break;
                case MOUSE_WHEEL_RIGHT: bname = "wheel_right"; break;
            }
            debug("\x1b[33mon_mouse_input\x1b[m: %s button: %s %sgrabbed: %d handled_in_kitty: %d\n", evname, bname, format_mods(modifiers), grabbed, handled);
        }
    }
    return handled;
}

static unsigned int
window_left(Window *w) {
    return w->render_data.geometry.left - w->padding.left - w->size_mismatch_padding.left;
}

static unsigned int
window_right(Window *w) {
    return w->render_data.geometry.right + w->padding.right + w->size_mismatch_padding.right;
}

static unsigned int
window_top(Window *w) {
    return w->render_data.geometry.top - w->padding.top - w->size_mismatch_padding.top;
}

static unsigned int
window_bottom(Window *w) {
    return w->render_data.geometry.bottom + w->padding.bottom + w->size_mismatch_padding.bottom;
}

static bool
contains_mouse(Window *w) {
    double x = global_state.callback_os_window->mouse_x, y = global_state.callback_os_window->mouse_y;
    return (w->visible && window_left(w) <= x && x < window_right(w) && window_top(w) <= y && y < window_bottom(w));
}

static bool
floating_window_area_contains_mouse(const Tab *t, Window *w) {
    // True if the mouse is anywhere over a visible floating window, including
    // its title bar, padding and border. Its margin is transparent, so the
    // mouse is over the windows below there. The outer edge of the border is
    // that of the frame of the window, see float_rects() in borders.py.
    if (!w->float_z || !w->visible || !w->render_data.screen) return false;
    const double mx = global_state.callback_os_window->mouse_x, my = global_state.callback_os_window->mouse_y;
    for (unsigned i = t->border_rects.num_base_rects; i < t->border_rects.num_border_rects; i++) {
        const BorderRect *r = t->border_rects.rect_buf + i;
        if (r->owner == w->id && r->is_frame) return r->px.left <= mx && mx < r->px.right && r->px.top <= my && my < r->px.bottom;
    }
    // No frame, use the whole area of the window
    const WindowGeometry *g = &w->render_data.geometry;
    double top = g->top, bottom = g->bottom;
    const WindowRenderData *trd = &w->window_title_render_data;
    if (trd->screen && trd->geometry.right > trd->geometry.left && trd->geometry.bottom > trd->geometry.top) {
        top = MIN(top, (double)trd->geometry.top);
        bottom = MAX(bottom, (double)trd->geometry.bottom);
    }
    const double x = global_state.callback_os_window->mouse_x, y = global_state.callback_os_window->mouse_y;
    return (double)g->left - g->spaces.left <= x && x < (double)g->right + g->spaces.right && top - g->spaces.top <= y && y < bottom + g->spaces.bottom;
}

static bool
border_contains_mouse(BorderRect *br, double tolerance, Edge *edges) {
    bool ans = false;
    double x = global_state.callback_os_window->mouse_x, y = global_state.callback_os_window->mouse_y;
    if ((int)br->px.left - tolerance <= x && x < (int)br->px.right + tolerance && (int)br->px.top - tolerance <= y && y < (int)br->px.bottom + tolerance) {
        ans = true;
        if (!br->horizontal) *edges |= br->border_type < 0 ? LEFT_EDGE : RIGHT_EDGE;
        else *edges |= br->border_type < 0 ? TOP_EDGE : BOTTOM_EDGE;
    }
    return ans;
}


static bool clamp_to_window = false;

static bool
cell_for_pos(Window *w, unsigned int *x, unsigned int *y, bool *in_left_half_of_cell, OSWindow *os_window) {
    WindowGeometry *g = &w->render_data.geometry;
    Screen *screen = w->render_data.screen;
    if (!screen) return false;
    unsigned int qx = 0, qy = 0;
    bool in_left_half = true;
    double mouse_x = global_state.callback_os_window->mouse_x;
    double mouse_y = global_state.callback_os_window->mouse_y;
    double left = g->left, top = g->top, right = g->right, bottom = g->bottom;
    w->mouse_pos.global_x = mouse_x - left + w->render_data.crop.x;
    w->mouse_pos.global_y = mouse_y - top + w->render_data.crop.y;
    if (clamp_to_window) {
        mouse_x = MIN(MAX(mouse_x, left), right);
        mouse_y = MIN(MAX(mouse_y, top), bottom);
    }
    if (mouse_x < left || mouse_y < top || mouse_x > right || mouse_y > bottom) return false;
    if (w->render_data.crop.enabled) {
        // Convert to a position on the full screen, of which only a part is shown
        mouse_x = MIN(mouse_x, right - 1) + w->render_data.crop.x;
        mouse_y = MIN(mouse_y, bottom - 1) + w->render_data.crop.y;
        right = left + (double)screen->columns * os_window->fonts_data->fcm.cell_width;
        bottom = top + (double)screen->lines * os_window->fonts_data->fcm.cell_height;
    }
    if (mouse_x >= right) {
        qx = screen->columns - 1;
        in_left_half = false;
    } else if (mouse_x >= g->left) {
        double xval = (double)(mouse_x - g->left) / os_window->fonts_data->fcm.cell_width;
        double fxval = floor(xval);
        qx = (unsigned int)fxval;
        in_left_half = (xval - fxval <= 0.5) ? true : false;
    }
    if (mouse_y >= bottom) qy = screen->lines - 1;
    else if (mouse_y >= g->top) { qy = (unsigned int)((double)(mouse_y - g->top - screen->pixel_scroll_offset_y) / os_window->fonts_data->fcm.cell_height); }
    if (UNLIKELY(screen->smooth_scroll_render.num_strip_cells) && mouse_y >= g->top && mouse_y < bottom) {
        // The cells of a shifted smooth scroll region are drawn shifted by its
        // offset, so map the pointer to the cell drawn under it. The partially
        // visible rows above and below the rectangle map to its edge rows.
        const SmoothScrollRender *sr = &screen->smooth_scroll_render;
        const double ch = os_window->fonts_data->fcm.cell_height, cw = os_window->fonts_data->fcm.cell_width;
        for (unsigned i = 0; i < sr->count; i++) {
            const SmoothScrollRenderRegion *r = sr->regions + i;
            if (!smooth_scroll_render_region_is_shifted(r) || qx < r->left || qx >= r->left + r->width || qy < r->top || qy >= r->top + r->height) continue;
            if (r->horizontal) {
                const double col = floor((mouse_x - g->left - r->left * cw - r->offset) / cw);
                qx = r->left + (unsigned)MAX(0., MIN(col, (double)(r->width - 1)));
            } else {
                const double row = floor((mouse_y - g->top - r->top * ch - r->offset) / ch);
                qy = r->top + (unsigned)MAX(0., MIN(row, (double)(r->height - 1)));
            }
            break;
        }
    }
    if (qx < screen->columns && qy < screen->lines) {
        *x = qx;
        *y = qy;
        *in_left_half_of_cell = in_left_half;
        if (screen->bidi_maps) screen_bidi_logical_click(screen, x, qy, in_left_half_of_cell);
        return true;
    }
    return false;
}

#define HANDLER(name) static void name(Window UNUSED *w, int UNUSED button, int UNUSED modifiers, unsigned int UNUSED window_idx)

static void
set_mouse_cursor_when_dragging(Screen *screen) {
    MouseShape expected_shape = OPT(pointer_shape_when_dragging);
    if (screen && screen->selections.count && screen->selections.items[0].rectangle_select) expected_shape = OPT(pointer_shape_when_dragging_rectangle);
    if (mouse_cursor_shape != expected_shape) {
        mouse_cursor_shape = expected_shape;
        set_mouse_cursor(mouse_cursor_shape);
    }
}

static void
update_drag(Window *w) {
    Screen *screen = w->render_data.screen;
    if (screen && screen->selections.in_progress) {
        screen_update_selection(screen, w->mouse_pos.cell_x, w->mouse_pos.cell_y, w->mouse_pos.in_left_half_of_cell, (SelectionUpdate){0});
    }
    set_mouse_cursor_when_dragging(screen);
}

static bool
do_drag_scroll(Window *w, bool upwards) {
    Screen *screen = w->render_data.screen;
    if (screen->linebuf == screen->main_linebuf) {
        finish_scroll_animation(screen);
        screen_history_scroll(screen, SCROLL_LINE, upwards);
        update_drag(w);
        if (mouse_cursor_shape != DEFAULT_POINTER) {
            mouse_cursor_shape = DEFAULT_POINTER;
            set_mouse_cursor(mouse_cursor_shape);
        }
        return true;
    }
    return false;
}

bool
drag_scroll(Window *w, OSWindow *frame) {
    unsigned int margin = frame->fonts_data->fcm.cell_height / 2;
    double y = frame->mouse_y;
    bool upwards = y <= (w->render_data.geometry.top + margin);
    if (upwards || y >= w->render_data.geometry.bottom - margin) {
        if (do_drag_scroll(w, upwards)) {
            frame->last_mouse_activity_at = monotonic();
            return true;
        }
    }
    return false;
}

static void
extend_selection(Window *w, bool ended, bool extend_nearest) {
    Screen *screen = w->render_data.screen;
    if (screen_has_selection(screen)) {
        screen_update_selection(
            screen,
            w->mouse_pos.cell_x,
            w->mouse_pos.cell_y,
            w->mouse_pos.in_left_half_of_cell,
            (SelectionUpdate){.ended = ended, .set_as_nearest_extend = extend_nearest});
    }
}

static void
set_mouse_cursor_for_screen(Screen *screen) {
    MouseShape s = screen_pointer_shape(screen);
    if (s != INVALID_POINTER) {
        mouse_cursor_shape = s;
    } else {
        if (screen->modes.mouse_tracking_mode == NO_TRACKING) {
            mouse_cursor_shape = OPT(default_pointer_shape);
        } else {
            mouse_cursor_shape = OPT(pointer_shape_when_grabbed);
        }
    }
}

static void
handle_mouse_movement_in_kitty(Window *w, int button, bool mouse_cell_changed) {
    Screen *screen = w->render_data.screen;
    if (screen->selections.in_progress && (button == global_state.active_drag_button)) {
        monotonic_t now = monotonic();
        if ((now - w->last_drag_scroll_at) >= ms_to_monotonic_t(20ll) || mouse_cell_changed) {
            update_drag(w);
            w->last_drag_scroll_at = now;
        }
    }
}

static bool
url_is_clickable_with(Screen *screen, int modifiers) {
    return OPT(url_mappings)[screen->modes.mouse_tracking_mode != NO_TRACKING] & (1ull << (modifiers & MOUSE_MAPPING_MODS_MASK));
}

static void
detect_url(Screen *screen, unsigned int x, unsigned int y, int modifiers) {
    const bool clickable = url_is_clickable_with(screen, modifiers);
    int hid = screen_detect_url(screen, x, y, clickable);
    const __typeof__(screen->current_hyperlink_under_mouse) previous = screen->current_hyperlink_under_mouse;
    zero_at_ptr(&screen->current_hyperlink_under_mouse);
    set_mouse_cursor_for_screen(screen);
    if (hid != 0) {
        if (clickable) mouse_cursor_shape = POINTER_POINTER;
        screen->current_hyperlink_under_mouse.has_detected_url = hid < 0;
        if (hid > 0) {
            screen->current_hyperlink_under_mouse.id = (hyperlink_id_type)hid;
            // The target is drawn at the column under the pointer
            screen->current_hyperlink_under_mouse.x = screen->bidi_maps ? screen_bidi_visual_x(screen, x, y) : x;
            screen->current_hyperlink_under_mouse.y = y;
        }
    }
    // The position of the displayed hyperlink target depends on the hovered cell
    if (OPT(show_hyperlink_targets) != SHOW_HYPERLINK_TARGETS_NEVER && global_state.callback_os_window &&
        (previous.id || screen->current_hyperlink_under_mouse.id) &&
        (previous.id != screen->current_hyperlink_under_mouse.id || previous.x != screen->current_hyperlink_under_mouse.x ||
         previous.y != screen->current_hyperlink_under_mouse.y))
        global_state.callback_os_window->needs_render = true;
}

static bool
should_handle_in_kitty(Window *w, Screen *screen, int button) {
    bool in_tracking_mode = (screen->modes.mouse_tracking_mode == ANY_MODE || (screen->modes.mouse_tracking_mode == MOTION_MODE && button >= 0));
    return !in_tracking_mode || global_state.active_drag_in_window == w->id;
}

static bool
set_mouse_position(Window *w, bool *mouse_cell_changed, bool *cell_half_changed) {
    unsigned int x = 0, y = 0;
    bool in_left_half_of_cell = false;
    if (!cell_for_pos(w, &x, &y, &in_left_half_of_cell, global_state.callback_os_window)) return false;
    *mouse_cell_changed = x != w->mouse_pos.cell_x || y != w->mouse_pos.cell_y;
    *cell_half_changed = in_left_half_of_cell != w->mouse_pos.in_left_half_of_cell;
    w->mouse_pos.cell_x = x;
    w->mouse_pos.cell_y = y;
    w->mouse_pos.in_left_half_of_cell = in_left_half_of_cell;
    return true;
}

// Scrollbar {{{
typedef enum { SCROLLBAR_HIT_NONE, SCROLLBAR_HIT_TRACK, SCROLLBAR_HIT_THUMB } ScrollbarHitType;

typedef struct {
    double left, right, top, bottom;
    double width, gap, hitbox_expansion;
} ScrollbarGeometry;


static bool
validate_scrollbar_state(const Window *w) {
    return w && w->render_data.screen && w->render_data.screen->historybuf && w->render_data.screen->historybuf->count > 0;
}

static ScrollbarGeometry
calculate_scrollbar_geometry(const Window *w) {
    ScrollbarGeometry geom = {0};
    if (!w || !w->render_data.screen) return geom;

    const WindowGeometry *g = &w->render_data.geometry;
    unsigned cell_width = w->render_data.screen->cell_size.width;
    geom.width = (double)OPT(scrollbar_width) * cell_width;
    if (w->scrollbar.is_hovering) geom.width = (double)OPT(scrollbar_hover_width) * cell_width;
    geom.gap = (double)OPT(scrollbar_gap) * cell_width;
    geom.hitbox_expansion = (double)OPT(scrollbar_hitbox_expansion) * cell_width;

    double right_edge = g->right + g->spaces.right;
    geom.left = right_edge - geom.gap - geom.width - geom.hitbox_expansion;
    geom.right = right_edge + geom.gap;
    geom.top = g->top - g->spaces.top;
    geom.bottom = g->bottom + g->spaces.bottom;

    return geom;
}

// Whether the scrollbar is shown or would be shown if the mouse were over it.
// The area of a scrollbar that cannot be shown, for instance, because the
// alternate screen is active or the window is not scrolled with the default
// visibility policy, must not take mouse events from the program.
static bool
scrollbar_can_be_shown(const Window *w) {
    return validate_scrollbar_state(w) && screen_has_scrollbar(w->render_data.screen, true);
}

static ScrollbarHitType
get_scrollbar_hit_type(const Window *w, double mouse_x, double mouse_y) {
    if (!w || !scrollbar_can_be_shown(w)) return SCROLLBAR_HIT_NONE;

    ScrollbarGeometry geom = calculate_scrollbar_geometry(w);

    if (mouse_x < geom.left || mouse_x > geom.right || mouse_y < geom.top || mouse_y > geom.bottom) { return SCROLLBAR_HIT_NONE; }

    OSWindow *os_window = global_state.callback_os_window;
    if (!os_window) return SCROLLBAR_HIT_TRACK;
    double mouse_window_fraction = mouse_y / os_window->viewport_height;
    unsigned cell_width = w->render_data.screen->cell_size.width;
    double hitbox_expansion_fraction = (double)(OPT(scrollbar_hitbox_expansion) * cell_width) / os_window->viewport_height;

    if (mouse_window_fraction >= (w->scrollbar.thumb_top - hitbox_expansion_fraction) &&
        mouse_window_fraction <= (w->scrollbar.thumb_bottom + hitbox_expansion_fraction)) {
        return SCROLLBAR_HIT_THUMB;
    }

    return SCROLLBAR_HIT_TRACK;
}

static void
handle_scrollbar_track_click(Window *w, double mouse_y) {
    if (!w) return;
    Screen *screen = w->render_data.screen;
    if (!validate_scrollbar_state(w)) return;
    finish_scroll_animation(screen);

    if (OPT(scrollbar_jump_on_click)) {
        ScrollbarGeometry geom = calculate_scrollbar_geometry(w);
        double scrollbar_height = geom.bottom - geom.top;
        double mouse_pane_fraction = (mouse_y - geom.top) / scrollbar_height;
        double target_scrolled_by = screen->historybuf->count * (1.0 - mouse_pane_fraction);
        screen_history_scroll_to_absolute(screen, target_scrolled_by);
    } else {
        OSWindow *os_window = global_state.callback_os_window;
        if (!os_window) return;
        double mouse_window_fraction = mouse_y / os_window->viewport_height;
        bool click_above_thumb = mouse_window_fraction < w->scrollbar.thumb_top;
        screen_history_scroll(screen, SCROLL_PAGE, click_above_thumb);
    }
}

static void
end_drag(Window *w) {
    Screen *screen = w->render_data.screen;
    global_state.active_drag_in_window = 0;
    global_state.active_drag_button = -1;
    active_drag_modifiers = -1;
    w->last_drag_scroll_at = 0;
    w->scrollbar.is_dragging = false;
    if (w->drag_source.potential_drag.type == POTENTIAL_DRAG_SELECTION) {
        // A press on selected text that never became a drag is an ordinary click.
        screen_start_selection(screen, w->mouse_pos.cell_x, w->mouse_pos.cell_y, w->mouse_pos.in_left_half_of_cell, false, EXTEND_CELL);
    }
    zero_at_ptr(&w->drag_source.potential_drag);
    zero_at_ptr(&w->drag_source.initial_left_press);

    if (global_state.callback_os_window &&
        get_scrollbar_hit_type(w, global_state.callback_os_window->mouse_x, global_state.callback_os_window->mouse_y) == SCROLLBAR_HIT_NONE) {
        mouse_cursor_shape = TEXT_POINTER;
        set_mouse_cursor(mouse_cursor_shape);
    }

    if (screen->selections.in_progress) {
        screen_update_selection(screen, w->mouse_pos.cell_x, w->mouse_pos.cell_y, w->mouse_pos.in_left_half_of_cell, (SelectionUpdate){.ended = true});
    }
}


static void
start_scrollbar_drag(Window *w, double mouse_y) {
    if (!w) return;
    Screen *screen = w->render_data.screen;
    if (!validate_scrollbar_state(w)) return;

    ScrollbarGeometry geom = calculate_scrollbar_geometry(w);
    double scrollbar_height = geom.bottom - geom.top;
    double mouse_pane_fraction = (mouse_y - geom.top) / scrollbar_height;
    w->scrollbar.is_dragging = true;
    w->scrollbar.drag_start_y = mouse_pane_fraction;
    w->scrollbar.drag_start_scrolled_by = screen->scrolled_by;
    w->scrollbar.drag_last_scrolled_by = screen->scrolled_by;
}

static void
handle_scrollbar_drag(Window *w, double mouse_y) {
    if (!w || !w->scrollbar.is_dragging || !validate_scrollbar_state(w)) return;
    Screen *screen = w->render_data.screen;
    finish_scroll_animation(screen);
    // Follow changes to scrolled_by not made by this drag, such as the viewport
    // being kept anchored while new output is added to the scrollback
    w->scrollbar.drag_start_scrolled_by += (double)screen->scrolled_by - (double)w->scrollbar.drag_last_scrolled_by;
    ScrollbarGeometry geom = calculate_scrollbar_geometry(w);
    double scrollbar_height = geom.bottom - geom.top;
    double mouse_pane_fraction = (mouse_y - geom.top) / scrollbar_height;
    double delta_y = mouse_pane_fraction - w->scrollbar.drag_start_y;
    double visible_fraction = (double)screen->lines / (screen->lines + screen->historybuf->count);
    unsigned cell_height = screen->cell_size.height;
    double min_thumb_height_fraction = ((double)OPT(scrollbar_min_handle_height) * cell_height) / scrollbar_height;
    double thumb_height = MAX(min_thumb_height_fraction, visible_fraction);
    double available_space = 1.0 - thumb_height;

    if (available_space > 0) {
        double scroll_fraction = delta_y / available_space;
        double target = w->scrollbar.drag_start_scrolled_by - scroll_fraction * screen->historybuf->count;
        double new_scrolled_by;
        if (target < 0) new_scrolled_by = 0;
        else if (target > screen->historybuf->count) new_scrolled_by = screen->historybuf->count;
        else new_scrolled_by = target;
        screen_history_scroll_to_absolute(screen, new_scrolled_by);
    }
    w->scrollbar.drag_last_scrolled_by = screen->scrolled_by;
}

static const MouseShape scrollbar_drag_mouse_cursor = NS_RESIZE_POINTER;

static bool
pointer_over_scrollbar(Window *w) {
    const OSWindow *osw = global_state.callback_os_window;
    if (!OPT(scrollbar_interactive) || !osw) return false;
    return w->scrollbar.is_dragging || get_scrollbar_hit_type(w, osw->mouse_x, osw->mouse_y) != SCROLLBAR_HIT_NONE;
}

static bool
handle_scrollbar_mouse(Window *w, int button, MouseAction action, int modifiers UNUSED) {
    if (!w || !OPT(scrollbar_interactive) || !global_state.callback_os_window) return false;

    double mouse_x = global_state.callback_os_window->mouse_x;
    double mouse_y = global_state.callback_os_window->mouse_y;

    if (action == MOVE && w->scrollbar.is_dragging) {
        handle_scrollbar_drag(w, mouse_y);
        mouse_cursor_shape = scrollbar_drag_mouse_cursor;
        set_mouse_cursor(mouse_cursor_shape);
        return true;
    }
    if (global_state.active_drag_in_window == w->id || global_state.tracked_drag_in_window == w->id) return false;

    ScrollbarHitType hit_type = get_scrollbar_hit_type(w, mouse_x, mouse_y);
    bool hovering = (hit_type != SCROLLBAR_HIT_NONE);
    update_scrollbar_hover_state(w, hovering);

    if (!hovering) return false;

    mouse_cursor_shape = DEFAULT_POINTER;
    set_mouse_cursor(mouse_cursor_shape);

    if (button == GLFW_MOUSE_BUTTON_LEFT && action != MOVE) {
        bool is_release = (action == RELEASE);

        if (is_release) {
            if (w->scrollbar.is_dragging) {
                end_drag(w);
            } else if (hit_type == SCROLLBAR_HIT_TRACK) {
                handle_scrollbar_track_click(w, mouse_y);
            }
        } else {
            if (hit_type == SCROLLBAR_HIT_THUMB) {
                start_scrollbar_drag(w, mouse_y);
                global_state.active_drag_in_window = w->id;
                global_state.active_drag_button = button;
            } else if (hit_type == SCROLLBAR_HIT_TRACK && OPT(scrollbar_jump_on_click)) {
                handle_scrollbar_track_click(w, mouse_y);
                start_scrollbar_drag(w, mouse_y);
                global_state.active_drag_in_window = w->id;
                global_state.active_drag_button = button;
            }
        }
    }

    return true;
}
// }}}

static double
distance(double x1, double y1, double x2, double y2) {
    return sqrt((x1 - x2) * (x1 - x2) + (y1 - y2) * (y1 - y2));
}

static double
radius_for_multiclick(void) {
    return 0.5 * (global_state.callback_os_window ? global_state.callback_os_window->fonts_data->fcm.cell_height : 8);
}

// Detailed reporting of mouse events {{{
// See the section on the detailed reporting of mouse events in docs/misc-protocol.rst

typedef enum DetailedMouseEventType {
    DETAILED_MOUSE_PRESS = 1,
    DETAILED_MOUSE_RELEASE = 2,
    DETAILED_MOUSE_MOTION = 3,
    DETAILED_MOUSE_SCROLL = 4,
    DETAILED_MOUSE_ENTER = 5,
    DETAILED_MOUSE_LEAVE = 6,
} DetailedMouseEventType;

typedef struct DetailedMousePosition {
    // 1-based cell
    unsigned x, y;
    // pixels relative to the top left corner of the first cell
    long long px, py;
} DetailedMousePosition;

static_assert(arraysz(((DetailedMouseEventsState *)0)->press_counts) > GLFW_MOUSE_BUTTON_LAST, "There must be a click count for every button");

// Whether simulated events are being written, which do not change the state of the reporting
static bool writing_simulated_events = false;

static bool
detailed_mouse_events(const Screen *screen) {
    return screen->modes.mDETAILED_MOUSE_EVENTS && screen->modes.mouse_tracking_mode != NO_TRACKING;
}

// The number of a GLFW button in the escape code
static unsigned
detailed_button_number(int button) {
    switch (button) {
        case GLFW_MOUSE_BUTTON_LEFT: return 1;
        case GLFW_MOUSE_BUTTON_MIDDLE: return 2;
        case GLFW_MOUSE_BUTTON_RIGHT: return 3;
        default: return (unsigned)button + 1; // back, forward and the others
    }
}

static unsigned
detailed_held_buttons(const Screen *screen) {
    unsigned ans = 0;
    for (int b = 0; b <= GLFW_MOUSE_BUTTON_LAST; b++) {
        if (screen->mouse_events.reported_buttons & (1u << b)) ans |= 1u << (detailed_button_number(b) - 1);
    }
    return ans;
}

// Formats a signed value, as the absolute value followed by the sub-parameter
// 1 when it is negative, as negative numbers are not valid in CSI parameters
static const char *
format_detailed_signed(char *buf, size_t sz, long long val) {
    if (val < 0) snprintf(buf, sz, "%llu:1", -(unsigned long long)val);
    else snprintf(buf, sz, "%lld", val);
    return buf;
}

// Returns the time of an event as reported to the program, in microseconds
// since the mode was turned on, rounded down to a whole millisecond, so that
// programs do not get precise timings of the user's input. Reported times never
// decrease, as events can come from different sources, such as the system and
// the synthesized momentum scrolling, whose clocks need not agree.
static unsigned long long
detailed_event_time(Screen *screen, monotonic_t timestamp) {
    const monotonic_t since_origin = timestamp - screen->mouse_events.clock_origin;
    unsigned long long ans = since_origin > 0 ? (unsigned long long)(since_origin / 1000000) * 1000u : 0;
    if (ans < screen->mouse_events.last_reported_time) ans = screen->mouse_events.last_reported_time;
    screen->mouse_events.last_reported_time = ans;
    return ans;
}

static monotonic_t
event_time_or_now(monotonic_t t) {
    if (t) return t;
    return current_event_time ? current_event_time : monotonic();
}

// The position of the mouse pointer to report to the program in w. When the
// pointer is not over a cell, the cell is the one nearest to it.
static DetailedMousePosition
detailed_mouse_position(Window *w) {
    DetailedMousePosition ans = {.x = w->mouse_pos.cell_x + 1, .y = w->mouse_pos.cell_y + 1};
    OSWindow *osw = global_state.callback_os_window;
    if (osw && osw->fonts_data) {
        const bool saved = clamp_to_window;
        clamp_to_window = true;
        unsigned x, y;
        bool in_left_half_of_cell;
        if (cell_for_pos(w, &x, &y, &in_left_half_of_cell, osw)) {
            ans.x = x + 1;
            ans.y = y + 1;
        }
        clamp_to_window = saved;
    }
    ans.px = llround(w->mouse_pos.global_x);
    ans.py = llround(w->mouse_pos.global_y);
    return ans;
}

// Writes the escape code for an event to the program. extra is the parameters
// specific to the type of the event, without the leading semi-colon.
static void
write_detailed_mouse_event(
    Screen *screen, DetailedMouseEventType type, int mods, monotonic_t t, const DetailedMousePosition *p, unsigned buttons, const char *extra) {
    DetailedMouseEventsState *s = &screen->mouse_events;
    if (!writing_simulated_events) {
        switch (type) {
            case DETAILED_MOUSE_ENTER:
                if (s->entered) return;
                s->entered = true;
                break;
            case DETAILED_MOUSE_LEAVE:
                if (!s->entered) return;
                s->entered = false;
                break;
            default:
                // Entering and leaving strictly alternate, starting with
                // entering, so the program is told the mouse is in the window,
                // if it was not already, for example, because the window
                // appeared under the mouse without the mouse moving
                if (!s->entered) write_detailed_mouse_event(screen, DETAILED_MOUSE_ENTER, mods, t, p, buttons, "");
                break;
        }
    }
    const uint32_t serial = screen_next_input_event_serial(screen);
    const unsigned long long us = detailed_event_time(screen, event_time_or_now(t));
    char px[32], py[32];
    const int n = snprintf(
        mouse_event_buf,
        sizeof(mouse_event_buf),
        ">%u:%u;%u;%u;%s;%s;%u;%u;%llu:%llu%s%sM",
        (unsigned)type,
        serial,
        p->x,
        p->y,
        format_detailed_signed(px, sizeof(px), p->px),
        format_detailed_signed(py, sizeof(py), p->py),
        buttons,
        1u + ((unsigned)mods & 0xff),
        us / 1000000,
        us % 1000000,
        extra[0] ? ";" : "",
        extra);
    if (n <= 0 || (size_t)n >= sizeof(mouse_event_buf)) {
        log_error("Detailed mouse event too long to encode");
        return;
    }
    s->last_position.x = p->x;
    s->last_position.y = p->y;
    s->last_position.px = p->px;
    s->last_position.py = p->py;
    s->last_position.valid = true;
    // Presses and releases by the user, not events simulated by kittens, can be
    // referred to by the program
    if ((type == DETAILED_MOUSE_PRESS || type == DETAILED_MOUSE_RELEASE) && !writing_simulated_events) screen_record_activation_serial(screen, serial);
    write_escape_code_to_child(screen, ESC_CSI, mouse_event_buf);
}

static void
report_detailed_mouse_event(Window *w, DetailedMouseEventType type, int mods, monotonic_t t, const char *extra) {
    Screen *screen = w->render_data.screen;
    const DetailedMousePosition p = detailed_mouse_position(w);
    write_detailed_mouse_event(screen, type, mods, t, &p, detailed_held_buttons(screen), extra);
}

static void
report_detailed_enter(Window *w, int mods) {
    Screen *screen = w->render_data.screen;
    if (screen && detailed_mouse_events(screen)) report_detailed_mouse_event(w, DETAILED_MOUSE_ENTER, mods, 0, "");
}

static void
report_detailed_leave(Window *w, int mods) {
    Screen *screen = w->render_data.screen;
    if (!screen || !detailed_mouse_events(screen)) return;
    // The window can be in another OS window than the one the event is for,
    // so the position is the last reported one
    const DetailedMouseEventsState *s = &screen->mouse_events;
    DetailedMousePosition p = {.x = w->mouse_pos.cell_x + 1, .y = w->mouse_pos.cell_y + 1};
    if (s->last_position.valid) p = (DetailedMousePosition){s->last_position.x, s->last_position.y, s->last_position.px, s->last_position.py};
    write_detailed_mouse_event(screen, DETAILED_MOUSE_LEAVE, mods, 0, &p, detailed_held_buttons(screen), "");
}

// Reports motion, if the position changed since the last reported event. If
// the mouse entering the window was not reported, reports that instead, as it
// has the position.
static void
report_detailed_motion(Window *w, int mods) {
    Screen *screen = w->render_data.screen;
    const DetailedMouseEventsState *s = &screen->mouse_events;
    const DetailedMousePosition p = detailed_mouse_position(w);
    if (s->entered && s->last_position.valid && s->last_position.px == p.px && s->last_position.py == p.py) return;
    write_detailed_mouse_event(screen, s->entered ? DETAILED_MOUSE_MOTION : DETAILED_MOUSE_ENTER, mods, 0, &p, detailed_held_buttons(screen), "");
}

// Reports a press and grabs the mouse for w, until the presses of all buttons
// reported to it are released
static void
report_detailed_press(Window *w, int button, int mods) {
    if (button < 0 || button > GLFW_MOUSE_BUTTON_LAST) return;
    Screen *screen = w->render_data.screen;
    DetailedMouseEventsState *s = &screen->mouse_events;
    const DetailedMousePosition p = detailed_mouse_position(w);
    const monotonic_t t = event_time_or_now(0);
    // Report entering before changing the state, so that it does not include this press
    if (!s->entered) write_detailed_mouse_event(screen, DETAILED_MOUSE_ENTER, mods, t, &p, detailed_held_buttons(screen), "");
    // The count uses the times as reported to the program
    const unsigned long long now = detailed_event_time(screen, t);
    const unsigned long long interval = OPT(click_interval) > 0 ? (unsigned long long)(OPT(click_interval) / 1000) : 0;
    unsigned count = 1;
    if (s->last_press.count && s->last_press.button == button && now - s->last_press.time <= interval &&
        distance(w->mouse_pos.global_x, w->mouse_pos.global_y, s->last_press.px, s->last_press.py) <= radius_for_multiclick())
        count = s->last_press.count + 1;
    s->last_press.button = button;
    s->last_press.count = count;
    s->last_press.time = now;
    s->last_press.px = w->mouse_pos.global_x;
    s->last_press.py = w->mouse_pos.global_y;
    s->press_counts[button] = count;
    s->reported_buttons |= 1u << button;
    if (!grab_window_id) {
        grab_window_id = w->id;
        // Any drag tracked for the legacy encodings is over, its release was lost
        global_state.tracked_drag_in_window = 0;
    }
    char extra[64];
    snprintf(extra, sizeof(extra), "%u;%u", detailed_button_number(button), count);
    write_detailed_mouse_event(screen, DETAILED_MOUSE_PRESS, mods, t, &p, detailed_held_buttons(screen), extra);
}

// Reports a release, if the press of the button was reported
static void
report_detailed_release(Window *w, int button, int mods) {
    if (button < 0 || button > GLFW_MOUSE_BUTTON_LAST) return;
    Screen *screen = w->render_data.screen;
    DetailedMouseEventsState *s = &screen->mouse_events;
    if (!(s->reported_buttons & (1u << button))) return;
    s->reported_buttons &= ~(1u << button);
    char extra[64];
    snprintf(extra, sizeof(extra), "%u;%u", detailed_button_number(button), s->press_counts[button]);
    report_detailed_mouse_event(w, DETAILED_MOUSE_RELEASE, mods, 0, extra);
}

// Returns the window that has grabbed the mouse, if any, ending the grab if
// it is no longer valid, for example, because the program turned off the
// reporting of mouse events
static Window *
grabbing_window(void) {
    if (!grab_window_id) return NULL;
    Window *w = window_for_id(grab_window_id);
    Screen *screen = w ? w->render_data.screen : NULL;
    if (screen && detailed_mouse_events(screen) && screen->mouse_events.reported_buttons) return w;
    grab_window_id = 0;
    return NULL;
}

// Reports the releases of all the buttons held in the window that grabbed the
// mouse and ends the grab, for when their releases will not be delivered, for
// example, because the mouse was taken over by drag and drop
static void
release_mouse_grab(int mods) {
    Window *w = grabbing_window();
    if (w) {
        for (int b = 0; b <= GLFW_MOUSE_BUTTON_LAST; b++) report_detailed_release(w, b, mods);
    }
    grab_window_id = 0;
}

void
cancel_mouse_grab(void) {
    release_mouse_grab(global_state.mods_at_last_key_or_button_event);
}
// }}}

static void
clear_click_queue(Window *w, int button) {
    if (0 <= button && button < (ssize_t)arraysz(w->click_queues)) w->click_queues[button].length = 0;
}

// NB: This can call into Python, which can re-alloc the windows array, so w
// must not be used after it returns. Keep it last in its callers.
static void
handle_potential_drag(Window *w, int button) {
    if (button != GLFW_MOUSE_BUTTON_LEFT || !w->drag_source.initial_left_press.at || OPT(drag_threshold) <= 0) return;
    if (distance(w->mouse_pos.global_x, w->mouse_pos.global_y, w->drag_source.initial_left_press.x, w->drag_source.initial_left_press.y) <= OPT(drag_threshold))
        return;
    zero_at_ptr(&w->drag_source.initial_left_press);
    Screen *screen = w->render_data.screen;
    // A native drag consumes the release event, including when canceled. Stop
    // tracking the local gesture before handing it to the window system,
    // otherwise the press lingers and the next one counts as a double click.
    clear_click_queue(w, button);
    if (w->drag_source.potential_drag.type == POTENTIAL_DRAG_SELECTION) {
        zero_at_ptr(&w->drag_source.potential_drag);
        global_state.active_drag_in_window = 0;
        global_state.active_drag_button = -1;
        set_mouse_cursor_for_screen(screen);
        if (screen->callbacks != Py_None) {
            PyObject *ret = PyObject_CallMethod(screen->callbacks, "drag_selection", NULL);
            if (ret) Py_DECREF(ret);
            else PyErr_Print();
        }
    } else if (w->drag_source.can_offer) {
        drag_offer_start_to_child(w, w->mouse_pos.cell_x, w->mouse_pos.cell_y, (int)w->mouse_pos.global_x, (int)w->mouse_pos.global_y);
        debug("Sent drag start event to child\n");
    } else if (w->drag_source.potential_drag.type == POTENTIAL_DRAG_URL) {
        w->drag_source.potential_drag.type = POTENTIAL_DRAG_NONE;
        screen_detect_url(screen, w->drag_source.potential_drag.x, w->drag_source.potential_drag.y, true);
        if (screen->current_hyperlink_under_mouse.id || screen->current_hyperlink_under_mouse.has_detected_url) {
            screen_open_url(screen, "drag_url");
            debug("Started URL drag\n");
        }
    }
}

HANDLER(handle_move_event) {
    const int all_modifiers = modifiers;
    modifiers &= ~GLFW_LOCK_MASK;

    if (handle_scrollbar_mouse(w, -1, MOVE, modifiers)) {
        // The scrollbar is not part of the window for the detailed reporting of mouse events
        report_detailed_leave(w, all_modifiers);
        return;
    }

    bool mouse_cell_changed = false;
    bool cell_half_changed = false;
    Screen *screen = w->render_data.screen;
    if (!set_mouse_position(w, &mouse_cell_changed, &cell_half_changed)) {
        if (w->scrollbar.is_hovering) { update_scrollbar_hover_state(w, false); }
        // The mouse is in the padding, which programs receiving detailed mouse
        // events are told about, but which kitty otherwise ignores
        if (screen && detailed_mouse_events(screen) && !should_handle_in_kitty(w, screen, button) &&
            (screen->modes.mouse_tracking_mode == ANY_MODE || screen->mouse_events.reported_buttons))
            report_detailed_motion(w, all_modifiers);
        return;
    }
    if (OPT(detect_urls)) detect_url(screen, w->mouse_pos.cell_x, w->mouse_pos.cell_y, modifiers);
    if (should_handle_in_kitty(w, screen, button)) {
        handle_mouse_movement_in_kitty(w, button, mouse_cell_changed | cell_half_changed);
    } else if (detailed_mouse_events(screen)) {
        // In mode 1002 only motion with a button held is reported, which the
        // program knows about only if its press was reported
        if (screen->modes.mouse_tracking_mode == ANY_MODE || screen->mouse_events.reported_buttons) report_detailed_motion(w, all_modifiers);
    } else {
        if (mouse_cell_changed || screen->modes.mouse_tracking_protocol == SGR_PIXEL_PROTOCOL) {
            int sz = encode_mouse_button(w, button, button >= 0 ? DRAG : MOVE, modifiers);
            if (sz > 0) {
                mouse_event_buf[sz] = 0;
                write_escape_code_to_child(screen, ESC_CSI, mouse_event_buf);
            }
        }
    }
    handle_potential_drag(w, button);
}

#define N(n) (q->clicks[q->length - (n)])

static bool
release_is_click(const Window *w, int button) {
    const ClickQueue *q = &w->click_queues[button];
    monotonic_t now = monotonic();
    return (
        q->length > 0 && distance(N(1).x, N(1).y, MAX(0, w->mouse_pos.global_x), MAX(0, w->mouse_pos.global_y)) <= radius_for_multiclick() &&
        now - N(1).at <= OPT(click_interval));
}

static unsigned
multi_click_count(const Window *w, int button) {
    const ClickQueue *q = &w->click_queues[button];
    const double radius = radius_for_multiclick();
    // Each earlier press must be close in time and space to the press after
    // it and also close in space to the latest press, so that a pointer
    // drifting slowly across several presses does not make a multi-click.
    if (!q->length) return 0;
    const Click *latest = &N(1);
    for (unsigned count = 1; count < q->length; count++) {
        const Click *press = &N(count), *prev = &N(count + 1);
        if (press->at - prev->at > OPT(click_interval) || distance(press->x, press->y, prev->x, prev->y) > radius ||
            distance(latest->x, latest->y, prev->x, prev->y) > radius)
            return count;
    }
    return q->length;
}


static void
add_press(Window *w, int button, int modifiers) {
    if (button < 0 || button >= (ssize_t)arraysz(w->click_queues)) return;
    modifiers &= ~GLFW_LOCK_MASK;
    ClickQueue *q = &w->click_queues[button];
    if (q->length == CLICK_QUEUE_SZ) {
        memmove(q->clicks, q->clicks + 1, sizeof(Click) * (CLICK_QUEUE_SZ - 1));
        q->length--;
    }
    monotonic_t now = monotonic();
    static unsigned long num = 0;
    N(0).at = now;
    N(0).button = button;
    N(0).modifiers = modifiers;
    N(0).x = MAX(0, w->mouse_pos.global_x);
    N(0).y = MAX(0, w->mouse_pos.global_y);
    N(0).num = ++num;
    q->length++;
    Screen *screen = w->render_data.screen;
    int count = multi_click_count(w, button);
    if (count > 1) {
        // Clear the queue before dispatching as the dispatch can run Python
        // code that adds windows, re-allocating the windows array, invalidating q
        if (count > 2) q->length = 0;
        if (screen) dispatch_mouse_event(w, button, count, modifiers, screen->modes.mouse_tracking_mode != 0);
    }
}
#undef N

bool
mouse_open_url(Window *w) {
    Screen *screen = w->render_data.screen;
    // Opening a URL must work even when hover highlighting is disabled, so
    // mark it, then remove the mark if there was no hover highlight before.
    const bool was_highlighted = screen->url_ranges.count > 0;
    screen_detect_url(screen, w->mouse_pos.cell_x, w->mouse_pos.cell_y, true);
    const bool opened = screen_open_url(screen, "open_url");
    if (!was_highlighted) screen_mark_url(screen, 0, 0, 0, 0);
    return opened;
}

bool
mouse_set_last_visited_cmd_output(Window *w) {
    Screen *screen = w->render_data.screen;
    return screen_set_last_visited_prompt(screen, w->mouse_pos.cell_y);
}

bool
mouse_select_cmd_output(Window *w) {
    Screen *screen = w->render_data.screen;
    return screen_select_cmd_output(screen, w->mouse_pos.cell_y);
}

bool
move_cursor_to_mouse_if_at_shell_prompt(Window *w) {
    Screen *screen = w->render_data.screen;
    int y = screen_cursor_at_a_shell_prompt(screen);
    if (y < 0 || (unsigned)y > w->mouse_pos.cell_y) return false;

    bool is_relative;
    if (screen_prompt_supports_click_events(screen, &is_relative)) {
        MousePosition mpos = w->mouse_pos;
        if (is_relative) mpos.cell_y -= y;
        int sz = encode_mouse_event_impl(&mpos, SGR_PROTOCOL, 1, PRESS, 0);
        if (sz > 0) {
            mouse_event_buf[sz] = 0;
            write_escape_code_to_child(screen, ESC_CSI, mouse_event_buf);
            return true;
        }
        return false;
    } else {
        return screen_fake_move_cursor_to_position(screen, w->mouse_pos.cell_x, w->mouse_pos.cell_y);
    }
}


void
send_pending_click_to_window(Window *w, int i) {
    const id_type wid = w->id;
    if (i < 0) {
        while (true) {
            w = window_for_id(wid);
            if (!w || !w->pending_clicks.num) break;
            send_pending_click_to_window(w, w->pending_clicks.num - 1);
        }
        return;
    }
    PendingClick pc = w->pending_clicks.clicks[i];
    remove_i_from_array(w->pending_clicks.clicks, (unsigned)i, w->pending_clicks.num);
    const ClickQueue *q = &w->click_queues[pc.button];
    // only send click if no presses have happened since the release that triggered
    // the click or if the subsequent press is too far or too late for a double click
    if (!q->length) return;
#define press(n) q->clicks[q->length - n]
    if (press(1).at <= pc.at || // latest press is before click release
        (q->length > 1 && press(2).num == pc.press_num &&
         (                                                                                       // penultimate press is the press that belongs to this click
             press(1).at - press(2).at > OPT(click_interval) ||                                  // too long between the presses for it to be a double click
             distance(press(1).x, press(1).y, press(2).x, press(2).y) > pc.radius_for_multiclick // presses are too far apart
             ))) {
        MousePosition current_pos = w->mouse_pos;
        w->mouse_pos = pc.mouse_pos;
        dispatch_mouse_event(w, pc.button, pc.count, pc.modifiers, pc.grabbed);
        w = window_for_id(wid);
        if (w) w->mouse_pos = current_pos;
    }
#undef press
}

static void
dispatch_possible_click(Window *w, int button, int modifiers) {
    Screen *screen = w->render_data.screen;
    int count = multi_click_count(w, button);
    if (release_is_click(w, button)) {
        ensure_space_for(&(w->pending_clicks), clicks, PendingClick, w->pending_clicks.num + 1, capacity, 4, true);
        PendingClick *pc = w->pending_clicks.clicks + w->pending_clicks.num++;
        zero_at_ptr(pc);
        const ClickQueue *q = &w->click_queues[button];
        pc->press_num = q->length ? q->clicks[q->length - 1].num : 0;
        pc->window_id = w->id;
        pc->mouse_pos = w->mouse_pos;
        pc->at = monotonic();
        pc->button = button;
        pc->count = count == 2 ? -3 : -2;
        pc->modifiers = modifiers;
        pc->grabbed = screen->modes.mouse_tracking_mode != 0;
        pc->radius_for_multiclick = radius_for_multiclick();
        add_main_loop_timer(OPT(click_interval), false, dispatch_pending_clicks, NULL, NULL);
    }
}

// Must be called for every button event before any early return, otherwise a
// pending drag lingers and fires on a later mouse move with no button held.
static void
clear_potential_drag(Window *w, int button, bool is_release) {
    zero_at_ptr(&w->drag_source.potential_drag);
    if (is_release && button == GLFW_MOUSE_BUTTON_LEFT) zero_at_ptr(&w->drag_source.initial_left_press);
}

// Needs an up-to-date w->mouse_pos, as the drag threshold is measured from it.
static void
arm_potential_drag(Window *w, int button) {
    if (button != GLFW_MOUSE_BUTTON_LEFT) return;
    w->drag_source.initial_left_press.x = w->mouse_pos.global_x;
    w->drag_source.initial_left_press.y = w->mouse_pos.global_y;
    w->drag_source.initial_left_press.at = monotonic();
}

HANDLER(handle_button_event) {
    const int all_modifiers = modifiers;
    modifiers &= ~GLFW_LOCK_MASK;
    OSWindow *osw = global_state.callback_os_window;
    if (!osw) return;

    Tab *t = osw->tabs + osw->active_tab;
    bool is_release = !osw->mouse_button_pressed[button];
    if (!is_release) w->last_user_input_at = monotonic();
    clear_potential_drag(w, button, is_release);

    if (handle_scrollbar_mouse(w, button, is_release ? RELEASE : PRESS, modifiers)) return;

    const id_type wid = w->id;
    // Clicking a floating window raises it, even when it has the focus, unless it is already topmost
    const bool needs_raise = w->float_z && window_idx + 1 < t->num_windows;
    if (osw->is_focused && (window_idx != t->active_window || needs_raise) && !is_release) {
        call_boss(switch_focus_to_in_active_tab, "K", t->windows[window_idx].id);
        // Python code can add windows, tabs and OS windows, re-allocating their arrays
        if (!(osw = global_state.callback_os_window) || !(w = window_for_id(wid))) return;
    }

    Screen *screen = w->render_data.screen;
    if (!screen) return;

    bool a, b;
    if (!set_mouse_position(w, &a, &b)) return;
    if (!is_release) arm_potential_drag(w, button);
    if (button == GLFW_MOUSE_BUTTON_LEFT && !is_release) osw->shader_anim_event_registry |= (1u << SHADER_ANIM_EVENT_POINTER_LEFT_BUTTON_PRESS);
    const bool handled = dispatch_mouse_event(w, button, is_release ? -1 : 1, modifiers, screen->modes.mouse_tracking_mode != 0);
    // the windows and tabs arrays might have been re-alloced in dispatch_mouse_event
    w = window_for_id(wid);
    if (!w || !(screen = w->render_data.screen)) return;
    if (!handled) {
        if (detailed_mouse_events(screen)) {
            // Releases are reported below, if their presses were reported
            if (!is_release) report_detailed_press(w, button, all_modifiers);
        } else if (screen->modes.mouse_tracking_mode != 0) {
            int sz = encode_mouse_button(w, button, is_release ? RELEASE : PRESS, modifiers);
            if (sz > 0) {
                mouse_event_buf[sz] = 0;
                write_escape_code_to_child(screen, ESC_CSI, mouse_event_buf);
            }
        }
    }
    // The release of every button whose press was reported is reported, even
    // if kitty also handled it
    if (w && is_release && w->render_data.screen && detailed_mouse_events(w->render_data.screen)) {
        report_detailed_release(w, button, all_modifiers);
        end_grab_after_release(all_modifiers);
        w = window_for_id(wid);
    }
    if (w) {
        if (is_release) dispatch_possible_click(w, button, modifiers);
        else add_press(w, button, modifiers);
    }
}

static int
currently_pressed_button(void) {
    for (int i = 0; i <= GLFW_MOUSE_BUTTON_LAST; i++) {
        if (global_state.callback_os_window->mouse_button_pressed[i]) return i;
    }
    return -1;
}

HANDLER(handle_event) {
    // The handlers remove the lock modifiers themselves, as programs receiving
    // detailed mouse events are told about them
    set_mouse_cursor_for_screen(w->render_data.screen);
    const id_type wid = w->id;
    set_currently_hovered_window(wid, modifiers, true);
    // Focusing a window, as for focus_follows_mouse, can raise a floating window, re-ordering the windows array
    OSWindow *osw = global_state.callback_os_window;
    if (!osw || !osw->num_tabs || !(w = window_for_id(wid))) return;
    Tab *t = osw->tabs + osw->active_tab;
    if (w < t->windows || w >= t->windows + t->num_windows) return;
    window_idx = (unsigned)(w - t->windows);
    if (button == -1) {
        button = currently_pressed_button();
        handle_move_event(w, button, modifiers, window_idx);
    } else {
        handle_button_event(w, button, modifiers, window_idx);
    }
}

static void
handle_window_title_bar_mouse(Window *w, int button, int modifiers, int action) {
    OSWindow *osw = global_state.callback_os_window;
    if (!osw) return;
    if (button > -1 || global_state.window_being_dragged.id) {
        call_boss(handle_window_title_bar_mouse, "KKddiii", osw->id, w->id, osw->mouse_x, osw->mouse_y, button, modifiers, action);
    }
}

static bool
tab_bar_selection_in_progress(const OSWindow *w) {
    // A mouse selection of text in the tab bar, see TabManager.handle_tab_bar_mouse()
    return w && w->tab_bar_render_data.screen && w->tab_bar_render_data.screen->selections.in_progress;
}

static void
handle_tab_bar_mouse(int button, int modifiers, int action) {
    set_currently_hovered_window(0, modifiers, false);
    OSWindow *w = global_state.callback_os_window;
    if (button == GLFW_MOUSE_BUTTON_LEFT && action == GLFW_RELEASE && global_state.tab_being_dragged.id && global_state.tab_being_dragged.drag_started &&
        !global_state.drag_source.is_active) {
        // Once a system drag and drop is active the release is consumed by it
        // and never delivered to us, so getting one here means the drag never
        // became a system DND: either glfwStartDrag failed/was not called yet
        // or the compositor silently ignored it (Wayland with a stale serial).
        // Clear the drag state so mouse handling is not redirected to the tab
        // bar forever, and swallow the release as it ended an aborted drag.
        zero_at_ptr(&global_state.tab_being_dragged);
        // re-render the tab bar in case it was drawn without the dragged tab
        if (w) w->tab_bar_data_updated = false;
        return;
    }
    // dont report motion events, as they are expensive and useless, except while dragging a tab or selecting text
    if (w && (button > -1 || global_state.tab_being_dragged.id || tab_bar_selection_in_progress(w))) {
        call_boss(handle_tab_bar_mouse, "Kddiii", w->id, w->mouse_x, w->mouse_y, button, modifiers, action);
    }
}

static bool
mouse_in_region(Region *r) {
    if (r->left == r->right) return false;
    OSWindow *w = global_state.callback_os_window;
    if (!w) return false;
    if (w->mouse_y < r->top || w->mouse_y >= r->bottom) return false;
    if (w->mouse_x < r->left || w->mouse_x >= r->right) return false;
    return true;
}

static unsigned
num_visible_windows(Tab *t) {
    unsigned ans = t->num_windows;
    for (unsigned i = 0; i < t->num_windows; i++)
        if (!t->windows[i].visible) ans--;
    return ans;
}

typedef struct MouseRegion {
    unsigned window_idx;
    bool in_tab_bar;
    bool in_title_bar;
    Edge window_border;
    Window *window;
} MouseRegion;

static MouseRegion
mouse_region(bool detect_borders, bool detect_title_bar) {
    MouseRegion ans = {0};
    Region central, tab_bar;
    const OSWindow *w = global_state.callback_os_window;
    os_window_regions(w, &central, &tab_bar);
    const bool in_central = mouse_in_region(&central);
    if (!in_central) {
        if ((tab_bar.left < central.left && w->mouse_x < central.left) || (tab_bar.right > central.right && w->mouse_x >= central.right) ||
            (tab_bar.top < central.top && w->mouse_y < central.top) || (tab_bar.bottom > central.bottom && w->mouse_y >= central.bottom))
            ans.in_tab_bar = true;
    }
    if (in_central && w->num_tabs > 0) {
        Tab *t = global_state.callback_os_window->tabs + global_state.callback_os_window->active_tab;
        // Floating windows are at the end of the windows array and are on top
        // of the other windows, so the topmost one under the mouse hides the
        // borders and windows below it
        unsigned float_under_mouse = t->num_windows;
        for (unsigned i = t->num_windows; i-- > 0 && t->windows[i].float_z;) {
            if (floating_window_area_contains_mouse(t, t->windows + i)) {
                float_under_mouse = i;
                break;
            }
        }
        const bool is_over_float = float_under_mouse < t->num_windows;
        const id_type float_id_under_mouse = is_over_float ? t->windows[float_under_mouse].id : 0;
        if (detect_borders && (is_over_float || num_visible_windows(t) > 1)) {
            id_type window_id = 0;
            double dpi = (w->fonts_data->logical_dpi_x + w->fonts_data->logical_dpi_y) / 2.;
            double tolerance = ((long)round((OPT(window_drag_tolerance) * (dpi / 72.0))));
            BorderRect *closest_vert = NULL, *closest_horiz = NULL;
            double closest_vert_dist = (double)UINT_MAX, closest_horiz_dist = (double)UINT_MAX;
            bool is_within_border_without_tolerance = false;
            for (unsigned i = 0; i < t->border_rects.num_border_rects; i++) {
                BorderRect *br = t->border_rects.rect_buf + i;
                if (!br->border_type) continue;
                // Over a floating window only its own borders count. Otherwise the borders of
                // floating windows count too, so that they can be grabbed from just outside.
                if (is_over_float && br->owner != float_id_under_mouse) continue;
                Edge edges = 0;
                if (border_contains_mouse(br, 0, &edges)) {
                    ans.window_border |= edges;
                    is_within_border_without_tolerance = true;
                    if (edges & (LEFT_EDGE | RIGHT_EDGE)) {
                        closest_vert_dist = -1;
                        closest_vert = NULL;
                    } else {
                        closest_horiz_dist = -1;
                        closest_horiz = NULL;
                    }
                    window_id = br->border_type < 0 ? -br->border_type : br->border_type;
                } else if (border_contains_mouse(br, tolerance, &edges)) {
                    unsigned width = br->px.right - br->px.left, height = br->px.bottom - br->px.top;
                    if (!br->horizontal) {
                        double d = br->px.left + width / 2. - w->mouse_x;
                        d = d * d;
                        if (d < closest_vert_dist) {
                            closest_vert_dist = d;
                            closest_vert = br;
                        }
                    } else {
                        double d = br->px.top + height / 2. - w->mouse_y;
                        d = d * d;
                        if (d < closest_horiz_dist) {
                            closest_horiz_dist = d;
                            closest_horiz = br;
                        }
                    }
                }
            }
            if (!is_within_border_without_tolerance) {
                // A border of a floating window and one of another window are never
                // combined into a corner, the nearer one is used
                if (closest_vert && closest_horiz && closest_vert->owner != closest_horiz->owner) {
                    if (closest_vert_dist <= closest_horiz_dist) closest_horiz = NULL;
                    else closest_vert = NULL;
                }
                if (closest_vert && border_contains_mouse(closest_vert, tolerance, &ans.window_border) && !window_id)
                    window_id = closest_vert->border_type < 0 ? -closest_vert->border_type : closest_vert->border_type;
                if (closest_horiz && border_contains_mouse(closest_horiz, tolerance, &ans.window_border) && !window_id)
                    window_id = closest_horiz->border_type < 0 ? -closest_horiz->border_type : closest_horiz->border_type;
            }
            if (ans.window_border) {
                // If a hovered scrollbar overlaps this border region, the
                // scrollbar takes precedence to avoid flickering when the
                // expanded hover-width scrollbar straddles the border.
                bool scrollbar_takes_precedence = false;
                if (OPT(scrollbar_interactive)) {
                    for (unsigned int i = 0; i < t->num_windows; i++) {
                        Window *win = t->windows + i;
                        if (!win->visible || !win->render_data.screen) continue;
                        if (win->scrollbar.is_hovering && get_scrollbar_hit_type(win, w->mouse_x, w->mouse_y) != SCROLLBAR_HIT_NONE) {
                            scrollbar_takes_precedence = true;
                            break;
                        }
                    }
                }
                if (!scrollbar_takes_precedence) {
                    if (window_id) {
                        for (unsigned int i = 0; i < t->num_windows; i++)
                            if (t->windows[i].id == window_id) {
                                ans.window = t->windows + i;
                                ans.window_idx = i;
                                break;
                            }
                    }
                    return ans;
                }
                ans.window_border = 0;
            }
        }
        // Searched from the end, so that floating windows are found before the windows below them
        for (unsigned int i = is_over_float ? float_under_mouse + 1 : t->num_windows; i-- > 0;) {
            Window *win = t->windows + i;
            // The title bar is checked first, as the area of the window used by
            // contains_mouse() extends over it by the padding of the window
            if (detect_title_bar && win->visible) {
                const WindowRenderData *trd = &win->window_title_render_data;
                if (trd->screen && trd->geometry.right > trd->geometry.left && trd->geometry.bottom > trd->geometry.top) {
                    if (w->mouse_x >= trd->geometry.left && w->mouse_x < trd->geometry.right && w->mouse_y >= trd->geometry.top &&
                        w->mouse_y < trd->geometry.bottom) {
                        ans.in_title_bar = true;
                        ans.window = win;
                        ans.window_idx = i;
                        break;
                    }
                }
            }
            if (contains_mouse(win) && win->render_data.screen) {
                ans.window_idx = i;
                ans.window = win;
                break;
            }
            // The mouse is over the decorations of a floating window, not the windows below it
            if (i == float_under_mouse) break;
        }
        // If no window was found via contains_mouse, check if the mouse is in any
        // window's scrollbar hit area. The scrollbar may be drawn in the margin
        // which is outside the area covered by contains_mouse.
        if (!ans.window && OPT(scrollbar_interactive)) {
            // Over a floating window only its own scrollbar counts
            for (unsigned int i = is_over_float ? float_under_mouse : 0; i < (is_over_float ? float_under_mouse + 1 : t->num_windows); i++) {
                Window *win = t->windows + i;
                if (!win->visible || !win->render_data.screen) continue;
                if (get_scrollbar_hit_type(win, w->mouse_x, w->mouse_y) != SCROLLBAR_HIT_NONE) {
                    ans.window_idx = i;
                    ans.window = win;
                    break;
                }
            }
        }
    }
    return ans;
}

// True if the OS window has a modal popup and the mouse is over anything
// other than it, input to which is blocked, see Window.is_modal_popup
static bool
outside_modal_popup(const OSWindow *osw, const MouseRegion *r) {
    const id_type m = modal_window_id(osw);
    return m && (!r->window || r->window->id != m);
}

void
focus_in_event(void) {
    // Ensure that no URL is highlighted and the mouse cursor is in default shape
    mouse_cursor_shape = TEXT_POINTER;
    MouseRegion r = mouse_region(false, false);
    if (r.window && r.window->render_data.screen) {
        screen_mark_url(r.window->render_data.screen, 0, 0, 0, 0);
        set_mouse_cursor_for_screen(r.window->render_data.screen);
    }
    set_mouse_cursor(mouse_cursor_shape);
}

void
update_mouse_pointer_shape(void) {
    mouse_cursor_shape = TEXT_POINTER;
    MouseRegion r = mouse_region(false, true);
    if (r.in_tab_bar) {
        mouse_cursor_shape = POINTER_POINTER;
    } else if (r.in_title_bar) {
        mouse_cursor_shape = POINTER_POINTER;
    } else if (r.window) {
        if (handle_scrollbar_mouse(r.window, -1, MOVE, 0)) {
            mouse_cursor_shape = scrollbar_drag_mouse_cursor;
        } else if (r.window->render_data.screen) {
            set_mouse_cursor_for_screen(r.window->render_data.screen);
            // Keep the pointer consistent with a link hover highlight
            if (r.window->render_data.screen->url_ranges.count && r.window->id == global_state.mouse_hover_in_window) mouse_cursor_shape = POINTER_POINTER;
        }
    }
    set_mouse_cursor(mouse_cursor_shape);
}

void
leave_event(int modifiers) {
    if (global_state.redirect_mouse_handling || global_state.active_drag_in_window || global_state.tracked_drag_in_window || grab_window_id) return;
    set_currently_hovered_window(0, modifiers, false);
}

static Window *
window_in_active_tab(OSWindow *osw, id_type window_id) {
    if (!osw || !osw->num_tabs) return NULL;
    Tab *t = osw->tabs + osw->active_tab;
    for (unsigned i = 0; i < t->num_windows; i++) {
        if (t->windows[i].id == window_id) return t->windows + i;
    }
    return NULL;
}

static bool
mouse_is_busy(void) {
    return global_state.redirect_mouse_handling || global_state.active_drag_in_window || global_state.tracked_drag_in_window || grab_window_id ||
           global_state.tab_being_dragged.id || global_state.window_being_dragged.id || global_state.active_drag_resize;
}

static Window *
hovered_window(OSWindow **osw) {
    const id_type wid = global_state.mouse_hover_in_window;
    if (!wid) return NULL;
    // The mouse can be over an OS window other than the one receiving events
    *osw = global_state.callback_os_window;
    Window *w = window_in_active_tab(*osw, wid);
    for (size_t i = 0; !w && i < global_state.num_os_windows; i++) {
        *osw = global_state.os_windows + i;
        w = window_in_active_tab(*osw, wid);
    }
    return w;
}

// Hovers the window under the mouse, telling the windows the mouse leaves and
// enters, needs global_state.callback_os_window
static void
update_hovered_window(int mods) {
    MouseRegion r = mouse_region(true, true);
    const bool hovers = r.window && !r.window_border && !r.in_title_bar && !outside_modal_popup(global_state.callback_os_window, &r);
    set_currently_hovered_window(hovers ? r.window->id : 0, mods, false);
}

// Ends the grab of the mouse when the last button whose press was reported to
// the grabbing window is released. The mouse may then be outside the window.
static void
end_grab_after_release(int mods) {
    if (!grab_window_id || grabbing_window()) return;
    grab_window_id = 0;
    update_hovered_window(mods);
}

// Handles an event while a window has grabbed the mouse, all events are
// reported to it, wherever the mouse is
static void
handle_grabbed_event(Window *w, int button, int modifiers, int action) {
    Screen *screen = w->render_data.screen;
    const int kitty_modifiers = modifiers & ~GLFW_LOCK_MASK;
    if (button < 0) {
        if (screen->modes.mouse_tracking_mode >= MOTION_MODE) report_detailed_motion(w, modifiers);
        // A drag can start the drag source protocol, must be last as it can call into Python
        handle_potential_drag(w, global_state.callback_os_window->mouse_button_pressed[GLFW_MOUSE_BUTTON_LEFT] ? GLFW_MOUSE_BUTTON_LEFT : -1);
        return;
    }
    if (button > GLFW_MOUSE_BUTTON_LAST) return;
    // Keep the position kitty uses up to date, as for button events in the window
    bool cell_changed, half_changed;
    clamp_to_window = true;
    set_mouse_position(w, &cell_changed, &half_changed);
    clamp_to_window = false;
    const id_type wid = w->id;
    const bool is_release = action == GLFW_RELEASE;
    // A press of a button that is already held means its release was lost
    if (!is_release) report_detailed_release(w, button, modifiers);
    const bool handled = dispatch_mouse_event(w, button, is_release ? -1 : 1, kitty_modifiers, true);
    // The windows array might have been re-alloced in dispatch_mouse_event
    if (!(w = window_for_id(wid)) || !w->render_data.screen) return;
    if (is_release) {
        report_detailed_release(w, button, modifiers);
        end_grab_after_release(modifiers);
        // Clicks for mouse_map, must be last as it can call into Python
        if ((w = window_for_id(wid))) dispatch_possible_click(w, button, kitty_modifiers);
    } else {
        if (!handled) report_detailed_press(w, button, modifiers);
        add_press(w, button, kitty_modifiers);
    }
}

void
update_mouse_hover_for_os_window(OSWindow *osw) {
    // Only when the mouse is over a window in this OS window, as otherwise
    // the position of the mouse in it is not known
    if (!global_state.mouse_hover_in_window || mouse_is_busy() || !osw->fonts_data) return;
    bool found = false;
    for (size_t t = 0; t < osw->num_tabs && !found; t++) {
        for (size_t i = 0; i < osw->tabs[t].num_windows && !found; i++) found = osw->tabs[t].windows[i].id == global_state.mouse_hover_in_window;
    }
    if (!found) return;
    OSWindow *callback_os_window = global_state.callback_os_window;
    global_state.callback_os_window = osw;
    update_hovered_window(global_state.mods_at_last_key_or_button_event);
    global_state.callback_os_window = callback_os_window;
}

void
detailed_mouse_events_changed(Screen *screen) {
    DetailedMouseEventsState *s = &screen->mouse_events;
    if (!detailed_mouse_events(screen)) {
        // Programs must consider all buttons released when the mode or mouse
        // tracking is turned off
        s->entered = false;
        s->reported_buttons = 0;
        return;
    }
    if (s->entered) return;
    // Tell the program if the mouse is in its window
    OSWindow *osw = NULL;
    Window *w = hovered_window(&osw);
    if (!w || w->render_data.screen != screen || mouse_is_busy()) return;
    OSWindow *callback_os_window = global_state.callback_os_window;
    global_state.callback_os_window = osw;
    report_detailed_enter(w, global_state.mods_at_last_key_or_button_event);
    global_state.callback_os_window = callback_os_window;
}

// Output can clear the link hover highlight, so keep the pointer and the
// hovered link consistent with it when the screen is under the mouse.
void
link_hover_cleared_by_output(Screen *screen) {
    OSWindow *osw;
    Window *w = hovered_window(&osw);
    if (!w || w->render_data.screen != screen) return;
    zero_at_ptr(&screen->current_hyperlink_under_mouse);
    if (mouse_cursor_shape != POINTER_POINTER || mouse_is_busy()) return;
    OSWindow *callback_os_window = global_state.callback_os_window;
    global_state.callback_os_window = osw;
    update_mouse_pointer_shape();
    global_state.callback_os_window = callback_os_window;
}

// Show or remove the link hover highlight in the window under the mouse when
// modifiers change without the mouse moving. Returns true if the highlight changed.
bool
update_link_hover_for_modifiers(int old_mods, int new_mods) {
    old_mods &= MOUSE_MAPPING_MODS_MASK;
    new_mods &= MOUSE_MAPPING_MODS_MASK;
    if (old_mods == new_mods || !OPT(detect_urls) || mouse_is_busy()) return false;
    OSWindow *osw;
    Window *w = hovered_window(&osw);
    if (!w) return false;
    Screen *screen = w->render_data.screen;
    if (!w->visible || !screen || w->scrollbar.is_hovering || w->scrollbar.is_dragging) return false;
    const bool was_highlighted = screen->url_ranges.count > 0;
    OSWindow *callback_os_window = global_state.callback_os_window;
    global_state.callback_os_window = osw;
    // The stored cell is stale when the mouse is in the window padding
    unsigned x, y;
    bool in_left_half_of_cell, over_cell = cell_for_pos(w, &x, &y, &in_left_half_of_cell, osw);
    bool changed = false;
    // Compare against what is displayed rather than old_mods as the mouse
    // tracking mode, and thus the applicable mappings, may have changed since
    if (over_cell ? was_highlighted != url_is_clickable_with(screen, new_mods) : was_highlighted) {
        if (over_cell) detect_url(screen, x, y, new_mods);
        else {
            screen_mark_url(screen, 0, 0, 0, 0);
            zero_at_ptr(&screen->current_hyperlink_under_mouse);
            set_mouse_cursor_for_screen(screen);
        }
        changed = was_highlighted != (screen->url_ranges.count > 0);
        set_mouse_cursor(mouse_cursor_shape);
    }
    global_state.callback_os_window = callback_os_window;
    return changed;
}

void
enter_event(int modifiers, bool cursor_moved) {
#ifdef __APPLE__
    // On cocoa there is no way to configure the window manager to
    // focus windows on mouse enter, so we do it ourselves
    if (OPT(focus_follows_mouse).on_cross && !global_state.callback_os_window->is_focused) {
        id_type wid = global_state.callback_os_window->id;
        focus_os_window(global_state.callback_os_window, false, NULL);
        if (!global_state.callback_os_window) {
            global_state.callback_os_window = os_window_for_id(wid);
            if (!global_state.callback_os_window) return;
        }
    }
#endif
    // If the mouse is grabbed send a move event to update the cursor position
    // since the last report.
    if (global_state.redirect_mouse_handling || global_state.active_drag_in_window || global_state.tracked_drag_in_window || grab_window_id) return;
    MouseRegion r = mouse_region(false, false);
    Window *w = r.window;
    if (outside_modal_popup(global_state.callback_os_window, &r)) {
        set_currently_hovered_window(0, modifiers, false);
        return;
    }
    const id_type hovered_window_id = w ? w->id : 0;
    set_currently_hovered_window(hovered_window_id, modifiers, cursor_moved);
    if (!w || r.in_tab_bar || r.in_title_bar) return;
    // Focusing a window, as for focus_follows_mouse, can raise a floating window, re-ordering the windows array
    if (!global_state.callback_os_window || !(w = window_for_id(hovered_window_id))) return;

    if (handle_scrollbar_mouse(w, -1, MOVE, modifiers)) return;

    bool mouse_cell_changed = false, cell_half_changed = false;
    if (!set_mouse_position(w, &mouse_cell_changed, &cell_half_changed)) return;
    Screen *screen = w->render_data.screen;
    int button = currently_pressed_button();
    if (!screen || should_handle_in_kitty(w, screen, button)) return;
    if (detailed_mouse_events(screen)) {
        report_detailed_motion(w, modifiers);
        return;
    }
    int sz = encode_mouse_button(w, button, button >= 0 ? DRAG : MOVE, modifiers);
    if (sz > 0) {
        mouse_event_buf[sz] = 0;
        write_escape_code_to_child(screen, ESC_CSI, mouse_event_buf);
    }
}


typedef enum MouseSelectionType {
    MOUSE_SELECTION_DRAG_OR_NORMAL_SELECT = -1,
    MOUSE_SELECTION_NORMAL,
    MOUSE_SELECTION_EXTEND,
    MOUSE_SELECTION_RECTANGLE,
    MOUSE_SELECTION_WORD,
    MOUSE_SELECTION_LINE,
    MOUSE_SELECTION_LINE_FROM_BEGIN,
    MOUSE_SELECTION_LINE_FROM_POINT,
    MOUSE_SELECTION_WORD_AND_LINE_FROM_POINT,
    MOUSE_SELECTION_MOVE_END,
    MOUSE_SELECTION_UPTO_SURROUNDING_WHITESPACE,
} MouseSelectionType;


void
mouse_selection(Window *w, int code, int button) {
    // A selection is ended by releasing the button that started it, which the
    // wheel pseudo buttons never do
    if (button < 0 || button > GLFW_MOUSE_BUTTON_LAST) return;
    zero_at_ptr(&w->drag_source.potential_drag);
    global_state.active_drag_in_window = w->id;
    global_state.active_drag_button = button;
    active_drag_modifiers = modifiers_of_dispatched_press;
    Screen *screen = w->render_data.screen;
    index_type start, end;
    unsigned int y1, y2;
#define S(mode)                                                                                                                                        \
    {                                                                                                                                                  \
        screen_start_selection(screen, w->mouse_pos.cell_x, w->mouse_pos.cell_y, w->mouse_pos.in_left_half_of_cell, false, mode);                      \
        screen_update_selection(                                                                                                                       \
            screen, w->mouse_pos.cell_x, w->mouse_pos.cell_y, w->mouse_pos.in_left_half_of_cell, (SelectionUpdate){.start_extended_selection = true}); \
    }

    switch ((MouseSelectionType)code) {
        case MOUSE_SELECTION_DRAG_OR_NORMAL_SELECT:
            screen_pause_rendering(screen, false, 0);
            if (button == GLFW_MOUSE_BUTTON_LEFT && OPT(drag_threshold) > 0) {
                if (!screen->selections.in_progress && screen_is_cell_selected(screen, w->mouse_pos.cell_x, w->mouse_pos.cell_y)) {
                    // Like iTerm2's mouseDownOnSelection: defer changing the
                    // selection until we can distinguish a click from a drag.
                    w->drag_source.potential_drag.type = POTENTIAL_DRAG_SELECTION;
                    return;
                }
                if (screen->current_hyperlink_under_mouse.id || screen->current_hyperlink_under_mouse.has_detected_url) {
                    w->drag_source.potential_drag.type = POTENTIAL_DRAG_URL;
                    w->drag_source.potential_drag.x = w->mouse_pos.cell_x;
                    w->drag_source.potential_drag.y = w->mouse_pos.cell_y;
                    global_state.active_drag_in_window = 0;
                    global_state.active_drag_button = -1;
                    return;
                }
            }
            /* fallthrough */
        case MOUSE_SELECTION_NORMAL:
            screen_start_selection(screen, w->mouse_pos.cell_x, w->mouse_pos.cell_y, w->mouse_pos.in_left_half_of_cell, false, EXTEND_CELL);
            break;
        case MOUSE_SELECTION_RECTANGLE:
            screen_start_selection(screen, w->mouse_pos.cell_x, w->mouse_pos.cell_y, w->mouse_pos.in_left_half_of_cell, true, EXTEND_CELL);
            break;
        case MOUSE_SELECTION_WORD:
            if (screen_selection_range_for_word(screen, w->mouse_pos.cell_x, w->mouse_pos.cell_y, &y1, &y2, &start, &end, true)) S(EXTEND_WORD);
            break;
        case MOUSE_SELECTION_LINE:
            if (screen_selection_range_for_line(screen, w->mouse_pos.cell_y, &start, &end)) S(EXTEND_LINE);
            break;
        case MOUSE_SELECTION_LINE_FROM_BEGIN:
            if (screen_selection_range_for_line(screen, w->mouse_pos.cell_y, &start, &end)) S(EXTEND_LINE_FROM_BEGIN);
            break;
        case MOUSE_SELECTION_LINE_FROM_POINT:
            if (screen_selection_range_for_line(screen, w->mouse_pos.cell_y, &start, &end) && end > w->mouse_pos.cell_x) S(EXTEND_LINE_FROM_POINT);
            break;
        case MOUSE_SELECTION_WORD_AND_LINE_FROM_POINT:
            if (screen_selection_range_for_line(screen, w->mouse_pos.cell_y, &start, &end) && end > w->mouse_pos.cell_x) S(EXTEND_WORD_AND_LINE_FROM_POINT);
            break;
        case MOUSE_SELECTION_EXTEND: extend_selection(w, false, true); break;
        case MOUSE_SELECTION_MOVE_END: extend_selection(w, false, false); break;
        case MOUSE_SELECTION_UPTO_SURROUNDING_WHITESPACE:
            // TODO: Implement me for people migrating from urxvt
            break;
    }
    set_mouse_cursor_when_dragging(screen);
#undef S
}

static const char *
border_name(int edges) {
    switch (edges) {
        case 0: return "none";
        case LEFT_EDGE: return "left";
        case RIGHT_EDGE: return "right";
        case TOP_EDGE: return "top";
        case BOTTOM_EDGE: return "bottom";
        case LEFT_EDGE | TOP_EDGE: return "top-left";
        case LEFT_EDGE | BOTTOM_EDGE: return "bottom-left";
        case RIGHT_EDGE | TOP_EDGE: return "top-right";
        case RIGHT_EDGE | BOTTOM_EDGE: return "bottom-right";
    }
    return "unknown";
}

static void
mouse_event_impl(const int button, int modifiers, int action) {
    MouseShape old_cursor = mouse_cursor_shape;
    unsigned int window_idx = 0;
    Window *w = NULL;
    OSWindow *osw = global_state.callback_os_window;

    if (OPT(debug_keyboard)) {
        if (button < 0) {
            debug("%s x: %.1f y: %.1f ", "\x1b[36mMove\x1b[m", osw->mouse_x, osw->mouse_y);
        } else {
            debug("%s mouse_button: %d %s", action == GLFW_RELEASE ? "\x1b[32mRelease\x1b[m" : "\x1b[31mPress\x1b[m", button, format_mods(modifiers));
        }
    }
    if (global_state.redirect_mouse_handling) {
        // The window that grabbed the mouse no longer gets its events
        if (grab_window_id) release_mouse_grab(modifiers);
        MouseRegion r = mouse_region(false, false);
        w = r.window;
        call_boss(
            mouse_event,
            "OK iiii dd",
            (r.in_tab_bar ? Py_True : Py_False),
            (w ? w->id : 0),
            action,
            modifiers,
            button,
            currently_pressed_button(),
            osw->mouse_x,
            osw->mouse_y);
        debug("mouse handling redirected\n");
        return;
    }
    if (global_state.active_drag_in_window) {
        if (button == -1) { // drag move
            w = window_for_id(global_state.active_drag_in_window);
            if (w) {
                if (currently_pressed_button() == global_state.active_drag_button) {
                    clamp_to_window = true;
                    Tab *t = osw->tabs + osw->active_tab;
                    for (window_idx = 0; window_idx < t->num_windows && t->windows[window_idx].id != w->id; window_idx++);
                    handle_move_event(w, currently_pressed_button(), modifiers, window_idx);
                    clamp_to_window = false;
                    debug("handled as drag move\n");
                    return;
                }
            }
        } else if (action == GLFW_RELEASE && button == global_state.active_drag_button) {
            w = window_for_id(global_state.active_drag_in_window);
            if (w) {
                const id_type wid = w->id;
                const int kitty_modifiers = modifiers & ~GLFW_LOCK_MASK;
                // Scrollbar drags are not started by a press dispatched to mouse_map
                const bool dispatch_release = !w->scrollbar.is_dragging && kitty_modifiers == active_drag_modifiers;
                end_drag(w);
                debug("handled as drag end\n");
                // The release is dispatched after the selection has ended, so
                // that release mappings can check it, and only if the modifiers
                // are those of the press that started the selection, so that,
                // for instance, releasing Alt before the button at the end of a
                // ctrl+alt rectangle selection does not trigger a ctrl release
                // mapping. As for releases outside drags, click mappings are
                // dispatched as well.
                if (dispatch_release) {
                    dispatch_mouse_event(w, button, -1, kitty_modifiers, w->render_data.screen->modes.mouse_tracking_mode != 0);
                    // The windows array might have been re-alloced in dispatch_mouse_event
                    w = window_for_id(wid);
                }
                if (w) dispatch_possible_click(w, button, kitty_modifiers);
                return;
            }
        }
    }
    if (grab_window_id) {
        Window *gw = grabbing_window();
        if (gw) {
            handle_grabbed_event(gw, button, modifiers, action);
            debug("handled by the window that grabbed the mouse\n");
            return;
        }
    }
    if (global_state.tracked_drag_in_window) {
        if (button == -1) { // drag move
            w = window_for_id(global_state.tracked_drag_in_window);
            if (w) {
                if (currently_pressed_button() == GLFW_MOUSE_BUTTON_LEFT) {
                    if (w->render_data.screen->modes.mouse_tracking_mode >= MOTION_MODE &&
                        w->render_data.screen->modes.mouse_tracking_protocol == SGR_PIXEL_PROTOCOL) {
                        clamp_to_window = true;
                        Tab *t = osw->tabs + osw->active_tab;
                        for (window_idx = 0; window_idx < t->num_windows && t->windows[window_idx].id != w->id; window_idx++);
                        handle_move_event(w, global_state.tracked_drag_button, modifiers, window_idx);
                        clamp_to_window = false;
                        debug("sent to child as drag move\n");
                        return;
                    }
                }
            }
        } else if (action == GLFW_RELEASE && button == GLFW_MOUSE_BUTTON_LEFT) {
            w = window_for_id(global_state.tracked_drag_in_window);
            if (w) {
                zero_at_ptr(&w->drag_source.initial_left_press);
                if (w->render_data.screen->modes.mouse_tracking_mode >= BUTTON_MODE && w->render_data.screen->modes.mouse_tracking_protocol >= SGR_PROTOCOL) {
                    global_state.tracked_drag_in_window = 0;
                    clamp_to_window = true;
                    Tab *t = osw->tabs + osw->active_tab;
                    for (window_idx = 0; window_idx < t->num_windows && t->windows[window_idx].id != w->id; window_idx++);
                    debug("sent to child as drag end\n");
                    handle_button_event(w, button, modifiers, window_idx);
                    clamp_to_window = false;
                    return;
                }
            }
        }
    }
    if (global_state.active_drag_resize) {
        if (button < 0) {
            call_boss(drag_resize_update, "dd", osw->mouse_x, osw->mouse_y);
            debug("drag resize updated\n");
        } else if (button == GLFW_MOUSE_BUTTON_LEFT && action == GLFW_RELEASE) {
            call_boss(drag_resize_end, "");
            global_state.active_drag_resize = 0;
            mouse_cursor_shape = DEFAULT_POINTER;
            set_mouse_cursor(mouse_cursor_shape);
            debug("drag resize ended\n");
        }
        return;
    }
    MouseRegion r = mouse_region(true, true);
    w = r.window;
    window_idx = r.window_idx;
    if (outside_modal_popup(osw, &r) && !global_state.tab_being_dragged.id && !global_state.window_being_dragged.id && !tab_bar_selection_in_progress(osw)) {
        // Only the modal popup gets input, drags in progress when it appeared are allowed to finish
        set_currently_hovered_window(0, modifiers, false);
        mouse_cursor_shape = DEFAULT_POINTER;
        if (mouse_cursor_shape != old_cursor) set_mouse_cursor(mouse_cursor_shape);
        if (button > -1 && action == GLFW_PRESS) call_boss(modal_input_blocked, "K", modal_window_id(osw));
        debug("blocked by modal popup\n");
        return;
    }
    const id_type hovered_window_id = w && !r.window_border && !r.in_title_bar ? w->id : 0;
    set_currently_hovered_window(hovered_window_id, modifiers, true);
    if (hovered_window_id) {
        // Focusing a window, as for focus_follows_mouse, can raise a floating window, re-ordering the windows array
        if (!(osw = global_state.callback_os_window)) return;
        r = mouse_region(true, true);
        w = r.window;
        window_idx = r.window_idx;
    }

    bool tab_bar_selecting = tab_bar_selection_in_progress(osw);
    if (tab_bar_selecting && ((button > -1 && action == GLFW_PRESS && !r.in_tab_bar) || (button < 0 && !osw->mouse_button_pressed[GLFW_MOUSE_BUTTON_LEFT]))) {
        // The release that should have ended the selection was lost, cancel
        // it so that this event goes where it belongs.
        call_boss(cancel_tab_bar_selection, "K", osw->id);
        tab_bar_selecting = false;
    }
    if (r.in_tab_bar || global_state.tab_being_dragged.id || tab_bar_selecting) {
        handle_tab_bar_mouse(button, modifiers, action);
        // the event may have started or ended a selection
        if (tab_bar_selection_in_progress(osw)) set_mouse_cursor_when_dragging(osw->tab_bar_render_data.screen);
        else mouse_cursor_shape = POINTER_POINTER;
        debug("handled by tab bar\n");
    } else if (
        r.in_title_bar && r.window && r.window->float_z && !global_state.window_being_dragged.id && button == GLFW_MOUSE_BUTTON_LEFT && action == GLFW_PRESS &&
        r.window->render_data.screen) {
        // Floating windows are moved by dragging their title bar, which is a drag resize with no edges
        mouse_cursor_shape = MOVE_POINTER;
        // Starting the drag can raise the window, which reorders the windows array, so do not use r.window after it
        const id_type window_id = r.window->id;
        RAII_PyObject(
            retval,
            PyObject_CallMethod(
                global_state.boss,
                "drag_resize_start",
                "iddKII",
                0,
                osw->mouse_x,
                osw->mouse_y,
                window_id,
                r.window->render_data.screen->cell_size.width,
                r.window->render_data.screen->cell_size.height));
        if (retval == NULL) PyErr_Print();
        else if (PyObject_IsTrue(retval)) global_state.active_drag_resize = window_id;
        debug("float move started\n");
    } else if ((r.in_title_bar && r.window) || global_state.window_being_dragged.id) {
        mouse_cursor_shape = POINTER_POINTER;
        Window *tw = r.window;
        if (!tw && global_state.window_being_dragged.id) { tw = window_for_window_id(global_state.window_being_dragged.id); }
        if (tw) handle_window_title_bar_mouse(tw, button, modifiers, action);
        debug("handled by window title bar\n");
    } else if (r.window_border) {
        debug("window border: %s window id: %llu\n", border_name(r.window_border), w ? w->id : 0);
        if (r.window_border & LEFT_EDGE) {
            if (r.window_border & TOP_EDGE) mouse_cursor_shape = NWSE_RESIZE_POINTER;
            else if (r.window_border & BOTTOM_EDGE) mouse_cursor_shape = NESW_RESIZE_POINTER;
            else mouse_cursor_shape = EW_RESIZE_POINTER;
        } else if (r.window_border & RIGHT_EDGE) {
            if (r.window_border & TOP_EDGE) mouse_cursor_shape = NESW_RESIZE_POINTER;
            else if (r.window_border & BOTTOM_EDGE) mouse_cursor_shape = NWSE_RESIZE_POINTER;
            else mouse_cursor_shape = EW_RESIZE_POINTER;
        } else if (r.window_border & (TOP_EDGE | BOTTOM_EDGE)) mouse_cursor_shape = NS_RESIZE_POINTER;
        if (w && button == GLFW_MOUSE_BUTTON_LEFT && w->render_data.screen) {
            // Starting the drag can raise a floating window, which reorders the windows array, so do not use w after it
            const id_type window_id = w->id;
            RAII_PyObject(
                retval,
                PyObject_CallMethod(
                    global_state.boss,
                    "drag_resize_start",
                    "iddKII",
                    r.window_border,
                    osw->mouse_x,
                    osw->mouse_y,
                    window_id,
                    w->render_data.screen->cell_size.width,
                    w->render_data.screen->cell_size.height));
            if (retval == NULL) {
                PyErr_Print();
                return;
            }
            if (PyObject_IsTrue(retval)) global_state.active_drag_resize = window_id;
        }
    } else if (w) {
        debug("grabbed: %d\n", w->render_data.screen->modes.mouse_tracking_mode != 0);
        // Button presses/releases in the padding around the cell area of the
        // window are mapped to the nearest cell, so that, for example,
        // selections can be started by pressing in the padding. Note that this
        // is deliberately not done for pure movement events so that merely
        // hovering over the padding does not cause URL detection and the like.
        // Also note that it does not apply to windows matched only because the
        // mouse is over their scrollbar, which can be drawn in the margin,
        // outside the window.
        clamp_to_window = button > -1 && contains_mouse(w);
        handle_event(w, button, modifiers, window_idx);
        clamp_to_window = false;
    } else {
        mouse_cursor_shape = DEFAULT_POINTER;
        debug("no window for event\n");
    }
    if (mouse_cursor_shape != old_cursor) set_mouse_cursor(mouse_cursor_shape);
}

void
mouse_event(const int button, int modifiers, int action, monotonic_t timestamp) {
    const monotonic_t saved = current_event_time;
    current_event_time = timestamp ? timestamp : monotonic();
    mouse_event_impl(button, modifiers, action);
    current_event_time = saved;
}

static int
scale_scroll(
    MouseTrackingMode mouse_tracking_mode, double offset, GLFWOffsetType offset_type, double *pending_scroll_pixels, int cell_size, int *last_v120_dir) {
// scale the scroll by the multiplier unless the mouse is grabbed. If the mouse is grabbed only change direction.
#define SCALE_SCROLL(which)                            \
    {                                                  \
        double scale = OPT(which);                     \
        if (mouse_tracking_mode) scale /= fabs(scale); \
        offset *= scale;                               \
    }
    int s = 0;
    switch (offset_type) {
        case GLFW_SCROLL_OFFEST_HIGHRES: {
            SCALE_SCROLL(touch_scroll_multiplier);
            double pixels = *pending_scroll_pixels + offset;
            if (fabs(pixels) < cell_size) {
                *pending_scroll_pixels = pixels;
                return 0;
            }
            s = (int)round(pixels) / cell_size;
            *pending_scroll_pixels = pixels - s * cell_size;
        } break;
        case GLFW_SCROLL_OFFEST_V120: {
            SCALE_SCROLL(wheel_scroll_multiplier);
            // One physical detent arrives as several VALUE120 events, so the
            // fractional remainder is carried to the next event. Detents do not
            // reliably total 120 units, and that carry is what lets an
            // undersized detent still scroll a line. On a direction change the
            // residual has the wrong sign, and would be cancelled out by the
            // first detent of the new direction rather than scrolling it, so
            // discard it. Scrolling in a single direction is unaffected.
            const int dir = offset > 0 ? 1 : -1;
            if (*last_v120_dir && dir != *last_v120_dir) *pending_scroll_pixels = 0;
            *last_v120_dir = dir;
            const double offset_lines = offset / 120.;
            const double pixels = *pending_scroll_pixels + offset_lines * cell_size;
            if (fabs(pixels) < cell_size) {
                *pending_scroll_pixels = pixels;
                return 0;
            }
            s = (int)round(pixels) / cell_size;
            *pending_scroll_pixels = pixels - s * cell_size;
        } break;
        case GLFW_SCROLL_OFFSET_LINES: {
            SCALE_SCROLL(wheel_scroll_multiplier);
            s = (int)round(offset);
            if (offset != 0) {
                const int min_lines = mouse_tracking_mode ? 1 : OPT(wheel_scroll_min_lines);
                if (min_lines > 0 && abs(s) < min_lines) s = offset > 0 ? min_lines : -min_lines;
                // Always add the minimum number of lines when it is negative
                else if (min_lines < 0) s = offset > 0 ? s - min_lines : s + min_lines;
                // apparently on cocoa some mice generate really small yoffset values
                // when scrolling slowly https://github.com/kovidgoyal/kitty/issues/1238
                if (s == 0) s = offset > 0 ? 1 : -1;
            }
            *pending_scroll_pixels = 0;
        } break;
    }
    return s;
#undef SCALE_SCROLL
}

// Number of mouse_map wheel steps in a scroll event: one per click for classic
// wheels, one per 120 units for high resolution wheels and one per
// MAPPED_SCROLL_STEP_PIXELS logical pixels of finger travel for touchpads, so
// that the step does not depend on the font size. Wheels count clicks, so only
// the sign of wheel_scroll_multiplier applies to them. direction is set to the
// sign of the scaled offset, so that partial steps have a direction too.
#define MAPPED_SCROLL_STEP_PIXELS 100.
static int
mapped_scroll_steps(GLFWOffsetType offset_type, double offset, double *pending, int *direction) {
    double step_size = 1;
    switch (offset_type) {
        case GLFW_SCROLL_OFFSET_LINES: offset *= copysign(1., OPT(wheel_scroll_multiplier)); break;
        case GLFW_SCROLL_OFFEST_V120:
            offset *= copysign(1., OPT(wheel_scroll_multiplier));
            step_size = 120;
            break;
        case GLFW_SCROLL_OFFEST_HIGHRES:
            offset *= OPT(touch_scroll_multiplier);
            step_size = MAPPED_SCROLL_STEP_PIXELS;
            break;
    }
    *direction = offset > 0 ? 1 : (offset < 0 ? -1 : 0);
    if (offset_type == GLFW_SCROLL_OFFSET_LINES) {
        // apparently on cocoa some mice generate really small offsets when
        // scrolling slowly, every event is at least one click
        *pending = 0;
        const int s = (int)round(offset);
        return s ? s : *direction;
    }
    if (*pending * offset < 0) *pending = 0; // direction reversed, start a fresh step
    *pending += offset;
    const int s = (int)(*pending / step_size);
    *pending -= s * step_size;
    return s;
}

// Bit i of wheel_mappings[button - MOUSE_WHEEL_UP][grabbed] is set when the wheel is mapped
// with the modifiers i, so that unmapped scrolling never calls into Python.
bool
set_wheel_mappings(PyObject *py_opts, Options *opts) {
    memset(opts->wheel_mappings, 0, sizeof(opts->wheel_mappings));
    RAII_PyObject(mousemap, PyObject_GetAttrString(py_opts, "mousemap"));
    if (!mousemap) return false;
    if (!PyDict_Check(mousemap)) {
        PyErr_SetString(PyExc_TypeError, "mousemap must be a dict");
        return false;
    }
    PyObject *key, *value;
    Py_ssize_t pos = 0;
    while (PyDict_Next(mousemap, &pos, &key, &value)) {
        // keys are MouseEvent(button, mods, repeat_count, grabbed)
        if (!PyTuple_Check(key) || PyTuple_GET_SIZE(key) < 4) {
            PyErr_SetString(PyExc_TypeError, "mousemap keys must be MouseEvent tuples");
            return false;
        }
        const long button = PyLong_AsLong(PyTuple_GET_ITEM(key, 0)), mods = PyLong_AsLong(PyTuple_GET_ITEM(key, 1));
        if (PyErr_Occurred()) return false;
        // modifiers outside the mask are stripped from events, so such a mapping can never match
        if (button < MOUSE_WHEEL_UP || button > MOUSE_WHEEL_RIGHT || (mods & ~MOUSE_MAPPING_MODS_MASK)) continue;
        const int grabbed = PyObject_IsTrue(PyTuple_GET_ITEM(key, 3));
        if (grabbed < 0) return false;
        opts->wheel_mappings[button - MOUSE_WHEEL_UP][grabbed] |= 1ull << mods;
    }
    return true;
}

// Bit i of url_mappings[grabbed] is set when a mouse button opens the hovered URL
// with the modifiers i, computed by finalize_mouse_mappings() in config.py
bool
set_url_mappings(PyObject *py_opts, Options *opts) {
    memset(opts->url_mappings, 0, sizeof(opts->url_mappings));
    RAII_PyObject(url_mappings, PyObject_GetAttrString(py_opts, "url_mappings"));
    if (!url_mappings) return false;
    if (!PyDict_Check(url_mappings)) {
        PyErr_SetString(PyExc_TypeError, "url_mappings must be a dict");
        return false;
    }
    for (size_t grabbed = 0; grabbed < arraysz(opts->url_mappings); grabbed++) {
        PyObject *mask = PyDict_GetItemWithError(url_mappings, grabbed ? Py_True : Py_False);
        if (!mask) {
            if (PyErr_Occurred()) return false;
            continue; // an empty dict, as in the unfinalized defaults, means no mappings
        }
        if (!PyLong_Check(mask)) {
            PyErr_SetString(PyExc_TypeError, "url_mappings values must be ints");
            return false;
        }
        opts->url_mappings[grabbed] = PyLong_AsUnsignedLongLong(mask);
        if (PyErr_Occurred()) return false;
    }
    return true;
}

static bool
wheel_is_mapped(int button, bool grabbed, int mods) {
    return OPT(wheel_mappings)[button - MOUSE_WHEEL_UP][grabbed] & (1ull << mods);
}

// Fires the wheel mouse_map actions for one axis of a scroll event. Returns
// true if the wheel is mapped for it, in which case the event is consumed even
// if it does not complete a step, so the screen does not also scroll.
static bool
dispatch_mapped_scroll_axis(OSWindow *osw, Window *w, const GLFWScrollEvent *ev, bool vertical, int mods, bool grabbed) {
    double *pending = vertical ? &osw->scroll.mapped_pending_pixels_y : &osw->scroll.mapped_pending_pixels_x;
    double p = *pending;
    int direction;
    // unscaled is in logical pixels for touchpads and equal to the offset otherwise
    const int steps = mapped_scroll_steps(ev->offset_type, vertical ? ev->unscaled.y : ev->unscaled.x, &p, &direction);
    // positive offsets are upwards and leftwards
    const int button = vertical ? (direction > 0 ? MOUSE_WHEEL_UP : MOUSE_WHEEL_DOWN) : (direction > 0 ? MOUSE_WHEEL_LEFT : MOUSE_WHEEL_RIGHT);
    if (!direction || !wheel_is_mapped(button, grabbed, mods)) {
        *pending = 0;
        return false;
    }
    *pending = p;
    if (steps) dispatch_mouse_event(w, button, abs(steps), ev->keyboard_modifiers, grabbed);
    return true;
}

// The mapped actions can run Python code that re-allocates the arrays of
// windows and OS windows. osw is always global_state.callback_os_window which
// is kept valid across such re-allocations, so look it and the window up again.
static bool
refetch_after_mapped_scroll(id_type os_window_id, id_type window_id, OSWindow **osw, Window **w) {
    *osw = global_state.callback_os_window;
    *w = NULL;
    if (!*osw || (*osw)->id != os_window_id) {
        *osw = NULL;
        return false;
    }
    *w = window_for_id(window_id);
    return *w != NULL;
}

// Returns true if either axis of the scroll event is mapped, in which case the
// whole event is consumed and the mapped gesture state of the OS window is
// updated. Note that osw and w must not be used after this function returns
// true as the mapped actions can run Python code that re-allocates the arrays
// they point into.
static bool
dispatch_mapped_scroll(OSWindow *osw, Window *w, const GLFWScrollEvent *ev, int mods, bool grabbed) {
    const id_type os_window_id = osw->id, window_id = w->id;
    // A partial step does not carry over to a different window, modifiers or mouse mode
    if (osw->scroll.mapped_window_id != window_id || osw->scroll.mapped_modifiers != mods || osw->scroll.mapped_grabbed != grabbed)
        osw->scroll.mapped_pending_pixels_x = osw->scroll.mapped_pending_pixels_y = 0;
    // Both axes are always dispatched, so that a diagonal gesture can fire both
    const bool consumed_y = ev->y_offset != 0.0 && dispatch_mapped_scroll_axis(osw, w, ev, true, mods, grabbed);
    if (consumed_y) refetch_after_mapped_scroll(os_window_id, window_id, &osw, &w);
    const bool consumed_x = osw && w && ev->x_offset != 0.0 && dispatch_mapped_scroll_axis(osw, w, ev, false, mods, grabbed);
    if (!consumed_x && !consumed_y) return false;
    refetch_after_mapped_scroll(os_window_id, window_id, &osw, &w);
    if (osw) {
        osw->scroll.mapped_window_id = window_id;
        osw->scroll.mapped_modifiers = mods;
        osw->scroll.mapped_grabbed = grabbed;
        osw->scroll.mapped_last_event_at = monotonic();
        osw->scroll.mapped_gesture = true;
    }
    return true;
}

// The longest gap between two scroll events that can belong to the same
// gesture. Touchpads report at least at display refresh rate while the fingers
// move, so this only has to outlast a dropped frame or two.
#define MAPPED_GESTURE_MAX_GAP_MS 200ll

// An unmapped event continues a mapped gesture only if it belongs to the same
// gesture, that is, it arrives promptly after the previous event of that
// gesture, in the same window and mouse mode with the same modifiers, and only
// scrolls along axes that have no mappings at all, for example, horizontal
// jitter during a vertical gesture. Otherwise the momentum of a following,
// unmapped gesture would be swallowed. Both the mouse mode and the elapsed time
// have to be checked because the set of mapped wheel buttons changes with the
// mode and a classic wheel has no end-of-gesture event, so without them an
// unmapped direction would stay swallowed indefinitely.
static bool
continues_mapped_gesture(const OSWindow *osw, const Window *w, const GLFWScrollEvent *ev, int mods, bool grabbed) {
    if (osw->scroll.mapped_window_id != w->id || osw->scroll.mapped_modifiers != mods || osw->scroll.mapped_grabbed != grabbed) return false;
    if (monotonic() - osw->scroll.mapped_last_event_at > ms_to_monotonic_t(MAPPED_GESTURE_MAX_GAP_MS)) return false;
    if (ev->y_offset != 0.0 && (wheel_is_mapped(MOUSE_WHEEL_UP, grabbed, mods) || wheel_is_mapped(MOUSE_WHEEL_DOWN, grabbed, mods))) return false;
    if (ev->x_offset != 0.0 && (wheel_is_mapped(MOUSE_WHEEL_LEFT, grabbed, mods) || wheel_is_mapped(MOUSE_WHEEL_RIGHT, grabbed, mods))) return false;
    return true;
}

static const char *
scroll_offset_type(GLFWOffsetType t) {
    switch (t) {
        case GLFW_SCROLL_OFFSET_LINES: return "lines";
        case GLFW_SCROLL_OFFEST_V120: return "v120";
        case GLFW_SCROLL_OFFEST_HIGHRES: return "highres";
    }
    return "";
}

static const char *
scroll_phase(GLFWMomentumType t) {
    switch (t) {
        case GLFW_NO_MOMENTUM_DATA: return "none";
        case GLFW_MOMENTUM_PHASE_MAY_BEGIN: return "may_begin";
        case GLFW_MOMENTUM_PHASE_BEGAN: return "began";
        case GLFW_MOMENTUM_PHASE_ACTIVE: return "active";
        case GLFW_MOMENTUM_PHASE_STATIONARY: return "stationary";
        case GLFW_MOMENTUM_PHASE_CANCELED: return "cancelled";
        case GLFW_MOMENTUM_PHASE_ENDED: return "ended";
    }
    return "";
}


// Scroll events in the detailed reporting of mouse events {{{

typedef enum WheelEventUnit { WHEEL_UNIT_V120 = 1, WHEEL_UNIT_PIXELS = 2 } WheelEventUnit;
enum { WHEEL_FLAG_MOMENTUM = 1, WHEEL_FLAG_INVERTED = 2 };

static unsigned
wheel_event_phase(const GLFWScrollEvent *ev) {
    switch (ev->momentum_type) {
        case GLFW_NO_MOMENTUM_DATA: break;
        case GLFW_MOMENTUM_PHASE_BEGAN: return 1;
        case GLFW_MOMENTUM_PHASE_STATIONARY:
        case GLFW_MOMENTUM_PHASE_ACTIVE: return 2;
        case GLFW_MOMENTUM_PHASE_ENDED: return 3;
        case GLFW_MOMENTUM_PHASE_CANCELED: return 4;
        case GLFW_MOMENTUM_PHASE_MAY_BEGIN: return 5;
    }
    switch (ev->phase) {
        case GLFW_SCROLL_PHASE_NONE: return 0;
        case GLFW_SCROLL_PHASE_BEGAN: return 1;
        case GLFW_SCROLL_PHASE_CHANGED: return 2;
        case GLFW_SCROLL_PHASE_ENDED: return 3;
        case GLFW_SCROLL_PHASE_CANCELLED: return 4;
        case GLFW_SCROLL_PHASE_MAY_BEGIN: return 5;
    }
    return 0;
}

static unsigned
wheel_event_source(GLFWScrollSource s) {
    switch (s) {
        case GLFW_SCROLL_SOURCE_UNKNOWN: return 0;
        case GLFW_SCROLL_SOURCE_WHEEL: return 1;
        case GLFW_SCROLL_SOURCE_FINGER: return 2;
        case GLFW_SCROLL_SOURCE_CONTINUOUS: return 3;
        case GLFW_SCROLL_SOURCE_WHEEL_TILT: return 4;
    }
    return 0;
}

// Converts a scroll multiplier to the whole number of thousandths sent in the
// escape code. A decimal point cannot be used as it is not a valid CSI
// parameter byte.
static unsigned
wheel_multiplier_in_thousandths(double val) {
    if (!isfinite(val) || val <= 0) return 0;
    const double ans = round(val * 1000);
    return ans > UINT_MAX ? UINT_MAX : (unsigned)ans;
}

// Adds delta to the unreported remainder and returns the whole part of the
// sum, keeping the fraction in remainder. A remainder from the opposite
// direction is discarded, as it would otherwise cancel part of the new delta.
static int
take_whole_wheel_delta(double delta, double *remainder) {
    if (delta * *remainder < 0) *remainder = 0;
    const double total = *remainder + delta;
    const double whole = trunc(total);
    *remainder = total - whole;
    if (whole > INT_MAX) return INT_MAX;
    if (whole < -INT_MAX) return -INT_MAX;
    return (int)whole;
}

// Reports a scroll event to the program as a detailed mouse event, unless it
// has nothing to report
static void
report_detailed_scroll(OSWindow *osw, Window *w, const GLFWScrollEvent *ev) {
    // GLFW offsets are positive upwards and leftwards, while the escape code
    // uses positive downwards and rightwards
    double dx = -ev->x_offset, dy = -ev->y_offset, multiplier;
    WheelEventUnit unit;
    switch (ev->offset_type) {
        case GLFW_SCROLL_OFFEST_HIGHRES:
            unit = WHEEL_UNIT_PIXELS;
            multiplier = OPT(touch_scroll_multiplier);
            break;
        case GLFW_SCROLL_OFFSET_LINES:
            dx *= 120;
            dy *= 120;
            /* fallthrough */
        case GLFW_SCROLL_OFFEST_V120:
        default:
            unit = WHEEL_UNIT_V120;
            multiplier = OPT(wheel_scroll_multiplier);
            break;
    }
    unsigned flags = ev->direction_inverted ? WHEEL_FLAG_INVERTED : 0;
    // Only the sign of the multiplier is applied to the deltas, the
    // magnitude is sent as a hint
    if (multiplier < 0) {
        dx = -dx;
        dy = -dy;
        flags ^= WHEEL_FLAG_INVERTED;
    }
    if (ev->momentum_type != GLFW_NO_MOMENTUM_DATA) flags |= WHEEL_FLAG_MOMENTUM;
    const unsigned phase = wheel_event_phase(ev);
    if (osw->scroll.reported_window_id != w->id || osw->scroll.reported_unit != (int)unit || phase == 1) {
        osw->scroll.reported_remainder_x = 0;
        osw->scroll.reported_remainder_y = 0;
        osw->scroll.reported_window_id = w->id;
        osw->scroll.reported_unit = unit;
    }
    const int idx = take_whole_wheel_delta(dx, &osw->scroll.reported_remainder_x);
    const int idy = take_whole_wheel_delta(dy, &osw->scroll.reported_remainder_y);
    // An event that neither scrolls a whole unit nor changes the phase has
    // nothing to report, its fraction is reported with a later event
    if (!idx && !idy && (phase == 0 || phase == 2)) return;
    char extra[128], sdx[32], sdy[32];
    snprintf(
        extra,
        sizeof(extra),
        "%s;%s;%d:%u;%u;%u;%u",
        format_detailed_signed(sdx, sizeof(sdx), idx),
        format_detailed_signed(sdy, sizeof(sdy), idy),
        unit,
        wheel_multiplier_in_thousandths(fabs(multiplier)),
        wheel_event_source(ev->source),
        phase,
        flags);
    report_detailed_mouse_event(w, DETAILED_MOUSE_SCROLL, ev->keyboard_modifiers, ev->timestamp, extra);
}

// Whether the mouse is in the window the scroll event being processed is
// for, as it can be for the active window when the mouse is not over a window
static bool scroll_event_in_reporting_area = true;

static bool
report_wheel_event(OSWindow *osw, Window *w, const GLFWScrollEvent *ev) {
    if (!detailed_mouse_events(w->render_data.screen)) return false;
    if (scroll_event_in_reporting_area) report_detailed_scroll(osw, w, ev);
    return true;
}
// }}}

static inline bool
pixel_scroll_enabled_for_screen(const Screen *screen) {
    return OPT(pixel_scroll) && screen->linebuf == screen->main_linebuf;
}

static id_type window_for_momentum_scroll = 0;
static bool main_screen_for_momentum_scroll = false;

static void
scroll_event_in_window(OSWindow *osw, Window *w, const GLFWScrollEvent *ev, unsigned cell_width, unsigned cell_height) {
    Screen *screen = w->render_data.screen;

    switch (ev->momentum_type) {
        case GLFW_NO_MOMENTUM_DATA: break;
        case GLFW_MOMENTUM_PHASE_BEGAN:
            window_for_momentum_scroll = w->id;
            main_screen_for_momentum_scroll = screen->linebuf == screen->main_linebuf;
            break;
        case GLFW_MOMENTUM_PHASE_STATIONARY:
        case GLFW_MOMENTUM_PHASE_ACTIVE:
            if (window_for_momentum_scroll != w->id || main_screen_for_momentum_scroll != (screen->linebuf == screen->main_linebuf)) return;
            break;
        case GLFW_MOMENTUM_PHASE_ENDED:
        case GLFW_MOMENTUM_PHASE_CANCELED: window_for_momentum_scroll = 0; break;
        case GLFW_MOMENTUM_PHASE_MAY_BEGIN: break;
    }
    if (ev->momentum_type == GLFW_NO_MOMENTUM_DATA) {
        const bool grabbed = screen->modes.mouse_tracking_mode != NO_TRACKING;
        const int mods = ev->keyboard_modifiers & MOUSE_MAPPING_MODS_MASK;
        if (dispatch_mapped_scroll(osw, w, ev, mods, grabbed)) return;
        if (osw->scroll.mapped_gesture) {
            osw->scroll.mapped_gesture = continues_mapped_gesture(osw, w, ev, mods, grabbed);
            // The gesture now extends to this event, so the next one is timed from here
            if (osw->scroll.mapped_gesture) osw->scroll.mapped_last_event_at = monotonic();
        }
        if (osw->scroll.mapped_gesture) return;
    } else if (osw->scroll.mapped_gesture) {
        // Inertial scrolling after a mapped gesture neither fires the mappings nor scrolls
        osw->scroll.mapped_pending_pixels_x = osw->scroll.mapped_pending_pixels_y = 0;
        osw->scroll.mapped_last_event_at = monotonic();
        // Once the momentum is spent the gesture is over, so a later unmapped
        // event in the same window with the same modifiers scrolls normally
        if (ev->momentum_type == GLFW_MOMENTUM_PHASE_ENDED || ev->momentum_type == GLFW_MOMENTUM_PHASE_CANCELED) osw->scroll.mapped_gesture = false;
        return;
    }
    if (report_wheel_event(osw, w, ev)) return;
    finish_scroll_animation(screen);
    if (ev->y_offset != 0.0) {
        if (screen->modes.mouse_tracking_mode == NO_TRACKING && pixel_scroll_enabled_for_screen(screen) &&
            (ev->offset_type == GLFW_SCROLL_OFFEST_HIGHRES || ev->offset_type == GLFW_SCROLL_OFFEST_V120)) {
            double delta_pixels;
            if (ev->offset_type == GLFW_SCROLL_OFFEST_HIGHRES) {
                delta_pixels = ev->y_offset * OPT(touch_scroll_multiplier);
            } else {
                const double offset_lines = (ev->y_offset / 120.) * OPT(wheel_scroll_multiplier);
                delta_pixels = offset_lines * cell_height;
            }
            osw->scroll.pending_pixels_y = 0.0;
            if (screen_apply_pixel_scroll(screen, delta_pixels) && screen->selections.in_progress) update_drag(w);
        } else {
            int s = scale_scroll(
                screen->modes.mouse_tracking_mode, ev->y_offset, ev->offset_type, &osw->scroll.pending_pixels_y, cell_height, &osw->scroll.last_v120_dir_y);
            if (s) {
                bool upwards = s > 0;
                if (screen->modes.mouse_tracking_mode) {
                    int sz = encode_mouse_scroll(w, upwards ? 4 : 5, ev->keyboard_modifiers);
                    if (sz > 0) {
                        mouse_event_buf[sz] = 0;
                        for (s = abs(s); s > 0; s--) { write_escape_code_to_child(screen, ESC_CSI, mouse_event_buf); }
                    }
                } else {
                    if (screen->linebuf == screen->main_linebuf) {
                        screen_history_scroll(screen, abs(s), upwards);
                        if (screen->selections.in_progress) update_drag(w);
                    } else fake_scroll(w, abs(s), upwards);
                }
            }
        }
    }
    if (ev->x_offset != 0.0) {
        int s = scale_scroll(
            screen->modes.mouse_tracking_mode, ev->x_offset, ev->offset_type, &osw->scroll.pending_pixels_x, cell_width, &osw->scroll.last_v120_dir_x);
        if (s) {
            if (screen->modes.mouse_tracking_mode) {
                int sz = encode_mouse_scroll(w, s > 0 ? 6 : 7, ev->keyboard_modifiers);
                if (sz > 0) {
                    mouse_event_buf[sz] = 0;
                    for (s = abs(s); s > 0; s--) { write_escape_code_to_child(screen, ESC_CSI, mouse_event_buf); }
                }
            }
        }
    }
}

void
scroll_event(const GLFWScrollEvent *ev) {
    debug(
        "\x1b[36mScroll\x1b[m type=%s x: %f y: %f momentum: %s modifiers: %s\n",
        scroll_offset_type(ev->offset_type),
        ev->x_offset,
        ev->y_offset,
        scroll_phase(ev->momentum_type),
        format_mods(ev->keyboard_modifiers));
    // allow scroll events even if window is not currently focused (in
    // which case on some platforms such as macOS the mouse location is zeroed so
    // window_for_event() does not work).
    OSWindow *osw = global_state.callback_os_window;
    if (!osw->is_focused && osw->handle) {
        double mouse_x, mouse_y;
        glfwGetCursorPos((GLFWwindow *)osw->handle, &mouse_x, &mouse_y);
        set_os_window_mouse_position(osw, mouse_x, mouse_y);
    }
    MouseRegion r = mouse_region(false, true);
    Window *w = r.window;
    // A window that has grabbed the mouse gets all events
    Window *gw = grabbing_window();
    if (gw) {
        w = gw;
        r.in_tab_bar = false;
    } else if (outside_modal_popup(osw, &r)) {
        debug("scroll blocked by modal popup\n");
        return;
    }
    // Programs are told only about events in their window
    const bool in_reporting_area = gw || (w && w == r.window && !r.in_title_bar && !pointer_over_scrollbar(w));
    if (!w && !r.in_tab_bar) {
        // fallback to last active window
        Tab *t = osw->tabs + osw->active_tab;
        if (t) w = t->windows + t->active_window;
    }
    if (!w) return;
    // Also update mouse cursor position while kitty OS window is not focused.
    // Allows scroll events to be delivered to the child with correct pointer coordinates even when
    // the window is not focused on macOS
    if (!osw->is_focused) {
        unsigned int x = 0, y = 0;
        bool in_left_half_of_cell;
        if (cell_for_pos(w, &x, &y, &in_left_half_of_cell, osw)) {
            w->mouse_pos.cell_x = x;
            w->mouse_pos.cell_y = y;
            w->mouse_pos.in_left_half_of_cell = in_left_half_of_cell;
        }
    }
    scroll_event_in_reporting_area = in_reporting_area;
    scroll_event_in_window(osw, w, ev, osw->fonts_data->fcm.cell_width, osw->fonts_data->fcm.cell_height);
    scroll_event_in_reporting_area = true;
}

// Sends an event simulated by a kitten as a detailed mouse event. The button
// uses the X11 numbering, as for the other encodings. Simulated events do not
// change the state of the reporting, such as the buttons held down.
static bool
send_simulated_detailed_mouse_event(Screen *screen, const DetailedMousePosition *p, int button, int action, int mods) {
    unsigned number = 0; // in the numbering of the escape code
    if (button >= 1 && button <= 3) number = button;
    else if (button >= 8 && button <= 11) number = button - 4;
    const unsigned bit = number ? 1u << (number - 1) : 0;
    char extra[128];
    switch (action) {
        case PRESS:
            if (button >= 4 && button <= 7) {
                // One click of a wheel, buttons 4 and 5 scroll up and down, 6 and 7 left and right
                char sdx[32], sdy[32];
                const int dx = button == 6 ? -120 : (button == 7 ? 120 : 0), dy = button == 4 ? -120 : (button == 5 ? 120 : 0);
                snprintf(extra, sizeof(extra), "%s;%s;1;0;0;0", format_detailed_signed(sdx, sizeof(sdx), dx), format_detailed_signed(sdy, sizeof(sdy), dy));
                write_detailed_mouse_event(screen, DETAILED_MOUSE_SCROLL, mods, 0, p, 0, extra);
                return true;
            }
            if (!number) return false;
            snprintf(extra, sizeof(extra), "%u;1", number);
            write_detailed_mouse_event(screen, DETAILED_MOUSE_PRESS, mods, 0, p, bit, extra);
            return true;
        case RELEASE:
            if (!number) return false;
            snprintf(extra, sizeof(extra), "%u;1", number);
            write_detailed_mouse_event(screen, DETAILED_MOUSE_RELEASE, mods, 0, p, 0, extra);
            return true;
        case DRAG: write_detailed_mouse_event(screen, DETAILED_MOUSE_MOTION, mods, 0, p, bit, ""); return true;
        case MOVE: write_detailed_mouse_event(screen, DETAILED_MOUSE_MOTION, mods, 0, p, 0, ""); return true;
    }
    return false;
}

static PyObject *
send_mouse_event(PyObject *self UNUSED, PyObject *args, PyObject *kw) {
    Screen *screen;
    int x, y, px = 0, py = 0, in_left_half_of_cell = 0;

    int button, action, mods;
    static const char *kwlist[] = {"screen", "cell_x", "cell_y", "button", "action", "mods", "pixel_x", "pixel_y", "in_left_half_of_cell", NULL};
    if (!PyArg_ParseTupleAndKeywords(
            args, kw, "O!iiiii|iip", (char **)kwlist, &Screen_Type, &screen, &x, &y, &button, &action, &mods, &px, &py, &in_left_half_of_cell))
        return NULL;

    MouseTrackingMode mode = screen->modes.mouse_tracking_mode;
    if (mode == ANY_MODE || (mode == MOTION_MODE && action != MOVE) || (mode == BUTTON_MODE && (action == PRESS || action == RELEASE))) {
        if (detailed_mouse_events(screen)) {
            const DetailedMousePosition p = {.x = x + 1, .y = y + 1, .px = px, .py = py};
            writing_simulated_events = true;
            const bool sent = send_simulated_detailed_mouse_event(screen, &p, button, action, mods);
            writing_simulated_events = false;
            if (sent) Py_RETURN_TRUE;
            Py_RETURN_FALSE;
        }
        MousePosition mpos = {.cell_x = x, .cell_y = y, .global_x = px, .global_y = py, .in_left_half_of_cell = in_left_half_of_cell};
        int sz = encode_mouse_event_impl(&mpos, screen->modes.mouse_tracking_protocol, button, action, mods);
        if (sz > 0) {
            mouse_event_buf[sz] = 0;
            write_escape_code_to_child(screen, ESC_CSI, mouse_event_buf);
            Py_RETURN_TRUE;
        }
    }
    Py_RETURN_FALSE;
}

static PyObject *
test_encode_mouse(PyObject *self UNUSED, PyObject *args) {
    unsigned int x, y;
    int mouse_tracking_protocol, button, action, mods;
    if (!PyArg_ParseTuple(args, "IIiiii", &x, &y, &mouse_tracking_protocol, &button, &action, &mods)) return NULL;
    MousePosition mpos = {.cell_x = x - 1, .cell_y = y - 1};
    int sz = encode_mouse_event_impl(&mpos, mouse_tracking_protocol, button, action, mods);
    return PyUnicode_FromStringAndSize(mouse_event_buf, sz);
}

// Make the presses in the click queue of a mock window older, to test the
// click interval without sleeping
static PyObject *
age_mock_window_clicks(PyObject *self UNUSED, PyObject *args) {
    PyObject *capsule;
    int button;
    double seconds;
    if (!PyArg_ParseTuple(args, "O!id", &PyCapsule_Type, &capsule, &button, &seconds)) return NULL;
    Window *w = PyCapsule_GetPointer(capsule, "Window");
    if (!w) return NULL;
    if (button < 0 || button >= (int)arraysz(w->click_queues)) {
        PyErr_SetString(PyExc_ValueError, "invalid button");
        return NULL;
    }
    ClickQueue *q = &w->click_queues[button];
    const monotonic_t delta = s_double_to_monotonic_t(seconds);
    for (unsigned i = 0; i < q->length; i++) q->clicks[i].at -= delta;
    Py_RETURN_NONE;
}

static PyObject *
mock_mouse_selection(PyObject *self UNUSED, PyObject *args) {
    PyObject *capsule;
    int button, code;
    if (!PyArg_ParseTuple(args, "O!ii", &PyCapsule_Type, &capsule, &button, &code)) return NULL;
    Window *w = PyCapsule_GetPointer(capsule, "Window");
    if (!w) return NULL;
    // send_mock_mouse_events() places a copy of the window in a mock tab and
    // updates the mouse position of that copy, so use it when present
    Window *live = window_for_id(w->id);
    mouse_selection(live ? live : w, code, button);
    Py_RETURN_NONE;
}

static PyObject *
send_mock_mouse_event_to_window(PyObject *self UNUSED, PyObject *args) {
    PyObject *capsule;
    int button, modifiers, is_release, clear_clicks, in_left_half_of_cell;
    unsigned int x, y;
    PyObject *pixel_x = Py_None, *pixel_y = Py_None;
    if (!PyArg_ParseTuple(
            args,
            "O!iipIIpp|OO",
            &PyCapsule_Type,
            &capsule,
            &button,
            &modifiers,
            &is_release,
            &x,
            &y,
            &clear_clicks,
            &in_left_half_of_cell,
            &pixel_x,
            &pixel_y))
        return NULL;
    Window *w = PyCapsule_GetPointer(capsule, "Window");
    if (!w) return NULL;
    if (clear_clicks) clear_click_queue(w, button);
    bool mouse_cell_changed = x != w->mouse_pos.cell_x || y != w->mouse_pos.cell_y || w->mouse_pos.in_left_half_of_cell != in_left_half_of_cell;
    // None means derive the pixel position from the cell, so that tests that do
    // not care about sub-cell positions stay terse. Negative values are legal.
    const double px = pixel_x == Py_None ? 10 * x : PyFloat_AsDouble(pixel_x);
    const double py = pixel_y == Py_None ? 20 * y : PyFloat_AsDouble(pixel_y);
    if (PyErr_Occurred()) return NULL;
    w->mouse_pos.global_x = px;
    w->mouse_pos.global_y = py;
    w->mouse_pos.cell_x = x;
    w->mouse_pos.cell_y = y;
    w->mouse_pos.in_left_half_of_cell = in_left_half_of_cell;
    static int last_button_pressed = GLFW_MOUSE_BUTTON_LEFT;
    if (button < 0) {
        if (button == -2) do_drag_scroll(w, true);
        else if (button == -3) do_drag_scroll(w, false);
        else {
            if (OPT(detect_urls)) detect_url(w->render_data.screen, x, y, modifiers);
            handle_mouse_movement_in_kitty(w, last_button_pressed, mouse_cell_changed);
            handle_potential_drag(w, last_button_pressed);
        }
    } else {
        if (global_state.active_drag_in_window && is_release && button == global_state.active_drag_button) {
            // Unlike mouse_event_impl(), mouse_map release mappings are not
            // dispatched after the selection ends, use send_mock_mouse_events()
            // to test them
            end_drag(w);
        } else {
            clear_potential_drag(w, button, is_release);
            if (!is_release) arm_potential_drag(w, button);
            dispatch_mouse_event(w, button, is_release ? -1 : 1, modifiers, w->render_data.screen->modes.mouse_tracking_mode != NO_TRACKING);
            if (!is_release) {
                last_button_pressed = button;
                add_press(w, button, modifiers);
            }
        }
    }
    return PyLong_FromLong(mouse_cursor_shape);
}

static PyObject *
update_mock_pointer(PyObject *self UNUSED, PyObject *args) {
    PyObject *capsule;
    int old_mods, new_mods, inside = 1, in_padding = 0;
    unsigned drag = 0, border = 0;
    const char *pointer_shape = NULL;
    PyObject *before_update = Py_None;
    if (!PyArg_ParseTuple(
            args, "O!ii|pIIzpO", &PyCapsule_Type, &capsule, &old_mods, &new_mods, &inside, &drag, &border, &pointer_shape, &in_padding, &before_update))
        return NULL;
    Window *w = PyCapsule_GetPointer(capsule, "Window");
    if (!w) return NULL;
    Screen *screen = w->render_data.screen;
    // Only the global state used by mouse handling is overridden, so that is all that is restored
    struct {
        OSWindow *callback_os_window;
        id_type mouse_hover_in_window, active_drag_in_window, tracked_drag_in_window, active_drag_resize, tab_being_dragged, window_being_dragged;
        bool redirect_mouse_handling;
        int mods_at_last_key_or_button_event;
    } saved = {
        global_state.callback_os_window,
        global_state.mouse_hover_in_window,
        global_state.active_drag_in_window,
        global_state.tracked_drag_in_window,
        global_state.active_drag_resize,
        global_state.tab_being_dragged.id,
        global_state.window_being_dragged.id,
        global_state.redirect_mouse_handling,
        global_state.mods_at_last_key_or_button_event};
    MouseShape saved_shape = mouse_cursor_shape;
    // The mock window is placed in a tab by value and copied back afterwards, so
    // that any heap state the handlers change stays owned by it. The second
    // window exists only to give the tab a border and owns nothing.
    const WindowGeometry saved_geometry = w->render_data.geometry;
    const WindowGeometry geometry = {.right = screen->columns * 10, .bottom = screen->lines * 20};
    Window windows[2] = {*w, {.id = w->id + 1, .visible = true, .render_data = {.screen = screen, .geometry = geometry}}};
    windows[0].render_data.geometry = geometry;
    const unsigned saved_padding_right = w->padding.right;
    windows[0].padding.right = 10;
    BorderRect rect = {.border_type = (int)w->id, .horizontal = border == 2};
    rect.px.left = (unsigned)w->mouse_pos.global_x;
    rect.px.right = rect.px.left + 1;
    rect.px.top = (unsigned)w->mouse_pos.global_y;
    rect.px.bottom = rect.px.top + 1;
    Tab tab = {.windows = windows, .num_windows = border ? 2 : 1};
    tab.border_rects.rect_buf = &rect;
    tab.border_rects.num_border_rects = border ? 1 : 0;
    struct {
        FONTS_DATA_HEAD
    } fonts = {.logical_dpi_x = 72, .logical_dpi_y = 72, .fcm = {.cell_width = 10, .cell_height = 20}};
    OSWindow osw = {
        .tabs = &tab,
        .num_tabs = 1,
        .has_too_few_tabs = true,
        .fonts_data = (FONTS_DATA_HANDLE)&fonts,
        .viewport_width = screen->columns * 10 + 10,
        .viewport_height = screen->lines * 20,
        .mouse_x = w->mouse_pos.global_x,
        .mouse_y = w->mouse_pos.global_y};
    global_state.callback_os_window = &osw;
    global_state.mouse_hover_in_window = global_state.active_drag_in_window = global_state.tracked_drag_in_window = global_state.active_drag_resize = 0;
    global_state.tab_being_dragged.id = global_state.window_being_dragged.id = 0;
    global_state.redirect_mouse_handling = false;
    global_state.mods_at_last_key_or_button_event = old_mods;
    mouse_event(-1, old_mods, -1, 0);
    if (in_padding) {
        osw.mouse_x = geometry.right + 5;
        mouse_event(-1, old_mods, -1, 0);
    }
    if (!inside) leave_event(old_mods);
    if (drag == 1) global_state.active_drag_in_window = w->id;
    else if (drag == 2) global_state.tracked_drag_in_window = w->id;
    global_state.mods_at_last_key_or_button_event = new_mods;
    bool updated = false, ok = true;
    if (before_update != Py_None) {
        RAII_PyObject(ret, PyObject_CallNoArgs(before_update));
        ok = ret != NULL;
    }
    if (ok && pointer_shape) {
        RAII_PyObject(ret, PyObject_CallMethod((PyObject *)screen, "change_pointer_shape", "ss", "=", pointer_shape));
        if (ret) update_mouse_pointer_shape();
    } else if (ok) updated = update_link_hover_for_modifiers(old_mods, new_mods);
    MouseShape result = mouse_cursor_shape;
    *w = windows[0];
    w->render_data.geometry = saved_geometry;
    w->padding.right = saved_padding_right;
    global_state.callback_os_window = saved.callback_os_window;
    global_state.mouse_hover_in_window = saved.mouse_hover_in_window;
    global_state.active_drag_in_window = saved.active_drag_in_window;
    global_state.tracked_drag_in_window = saved.tracked_drag_in_window;
    global_state.active_drag_resize = saved.active_drag_resize;
    global_state.tab_being_dragged.id = saved.tab_being_dragged;
    global_state.window_being_dragged.id = saved.window_being_dragged;
    global_state.redirect_mouse_handling = saved.redirect_mouse_handling;
    global_state.mods_at_last_key_or_button_event = saved.mods_at_last_key_or_button_event;
    mouse_cursor_shape = saved_shape;
    if (PyErr_Occurred()) return NULL;
    return Py_BuildValue("(iO)", result, updated ? Py_True : Py_False);
}

// Sends a sequence of events from the OS to a mock OS window containing only
// the window, which has cells 10 by 20 pixels, the first one at (20, 20), and
// padding of 10 pixels on all sides, so the window spans from (10, 10) to
// (30 + 10 * columns, 30 + 20 * lines). The OS window extends 50 pixels beyond
// it to the right and bottom. Each event is a tuple of: (kind, button, x, y, t,
// mods) where x and y are in the OS window, t is the time of the event in
// microseconds since the detailed reporting of mouse events was turned on, or
// negative for none, and kind is one of: press, release, move, scroll (button
// is the number of wheel clicks downwards), leave or enter (the mouse leaves or
// enters the OS window), hide or show (the window is hidden or shown, as when
// switching tabs). Or (call, callable), to call it, for example, to change
// modes while the mouse is over the window. The state of the mouse, such as the
// window it is over, is kept from one call to the next, until reset is true.
static PyObject *
send_mock_mouse_events(PyObject *self UNUSED, PyObject *args) {
    static struct {
        id_type mouse_hover_in_window, grab_window_id;
        bool mouse_button_pressed[GLFW_MOUSE_BUTTON_LAST + 1];
    } mock_state = {0};
    PyObject *capsule, *events;
    int reset = 0;
    if (!PyArg_ParseTuple(args, "O!O!|p", &PyCapsule_Type, &capsule, &PyList_Type, &events, &reset)) return NULL;
    Window *w = PyCapsule_GetPointer(capsule, "Window");
    if (!w) return NULL;
    if (reset) zero_at_ptr(&mock_state);
    Screen *screen = w->render_data.screen;
    struct {
        OSWindow *callback_os_window;
        id_type mouse_hover_in_window, active_drag_in_window, tracked_drag_in_window, grab_window_id;
    } saved = {
        global_state.callback_os_window,
        global_state.mouse_hover_in_window,
        global_state.active_drag_in_window,
        global_state.tracked_drag_in_window,
        grab_window_id};
    MouseShape saved_shape = mouse_cursor_shape;
    // The window is placed in the tab by value and copied back afterwards, see update_mock_pointer()
    const WindowGeometry saved_geometry = w->render_data.geometry;
    const __typeof__(w->padding) saved_padding = w->padding;
    const WindowGeometry geometry = {.left = 20, .top = 20, .right = 20 + screen->columns * 10, .bottom = 20 + screen->lines * 20};
    Window windows[1] = {*w};
    windows[0].render_data.geometry = geometry;
    windows[0].padding.left = windows[0].padding.top = windows[0].padding.right = windows[0].padding.bottom = 10;
    windows[0].visible = true;
    Tab tab = {.windows = windows, .num_windows = 1};
    struct {
        FONTS_DATA_HEAD
    } fonts = {.logical_dpi_x = 72, .logical_dpi_y = 72, .fcm = {.cell_width = 10, .cell_height = 20}};
    OSWindow osw = {
        .tabs = &tab,
        .num_tabs = 1,
        .has_too_few_tabs = true,
        .fonts_data = (FONTS_DATA_HANDLE)&fonts,
        .viewport_width = geometry.right + 10 + 50,
        .viewport_height = geometry.bottom + 10 + 50};
    memcpy(osw.mouse_button_pressed, mock_state.mouse_button_pressed, sizeof(mock_state.mouse_button_pressed));
    global_state.callback_os_window = &osw;
    global_state.active_drag_in_window = 0;
    global_state.mouse_hover_in_window = mock_state.mouse_hover_in_window;
    global_state.tracked_drag_in_window = 0;
    grab_window_id = mock_state.grab_window_id;
    bool ok = true;
    for (Py_ssize_t i = 0; ok && i < PyList_GET_SIZE(events); i++) {
        PyObject *ev = PyList_GET_ITEM(events, i);
        if (!PyTuple_Check(ev) || PyTuple_GET_SIZE(ev) < 2) {
            PyErr_SetString(PyExc_TypeError, "events must be tuples");
            ok = false;
            break;
        }
        const char *kind = PyUnicode_AsUTF8(PyTuple_GET_ITEM(ev, 0));
        if (!kind) {
            ok = false;
            break;
        }
        if (strcmp(kind, "call") == 0) {
            RAII_PyObject(ret, PyObject_CallNoArgs(PyTuple_GET_ITEM(ev, 1)));
            ok = ret != NULL;
            continue;
        }
        int button, mods;
        double x, y;
        long long t;
        if (!PyArg_ParseTuple(ev, "siddLi", &kind, &button, &x, &y, &t, &mods)) {
            ok = false;
            break;
        }
        const monotonic_t timestamp = t < 0 ? 0 : screen->mouse_events.clock_origin + t * 1000;
        if (strncmp(kind, "tablet_", 7) == 0) {
            const bool release = strcmp(kind, "tablet_release") == 0;
            const bool press = strcmp(kind, "tablet_press") == 0;
            const GLFWTabletButtonEvent change = {.button = button, .action = press ? GLFW_PRESS : GLFW_RELEASE};
            const GLFWTabletEvent event = {
                .tool_id = 1,
                .type = GLFW_TABLET_PEN,
                .keyboard_modifiers = mods,
                .timestamp = timestamp,
                .has_position = true,
                .moved = strcmp(kind, "tablet_move") == 0,
                .x = x,
                .y = y,
                .left = strcmp(kind, "tablet_leave") == 0,
                .canceled = strcmp(kind, "tablet_cancel") == 0,
                .num_buttons = press || release,
                .buttons = &change};
            // as for mouse releases below, there is no event loop to dispatch delayed clicks
            if (release || event.left || event.canceled)
                for (size_t j = 0; j < arraysz(windows[0].click_queues); j++) windows[0].click_queues[j].length = 0;
            osw.viewport_x_ratio = osw.viewport_y_ratio = 2;
            on_tablet_input(&event);
            continue;
        }
        osw.mouse_x = x;
        osw.mouse_y = y;
        if (strcmp(kind, "press") == 0 || strcmp(kind, "release") == 0) {
            if (button < 0 || button > GLFW_MOUSE_BUTTON_LAST) {
                PyErr_SetString(PyExc_ValueError, "invalid button");
                ok = false;
                break;
            }
            const bool is_press = kind[0] == 'p';
            // There is no event loop to dispatch clicks to kitty from
            if (!is_press) windows[0].click_queues[button].length = 0;
            osw.mouse_button_pressed[button] = is_press;
            mouse_event(button, mods, is_press ? GLFW_PRESS : GLFW_RELEASE, timestamp);
        } else if (strcmp(kind, "move") == 0) {
            mouse_event(-1, mods, -1, timestamp);
        } else if (strcmp(kind, "scroll") == 0) {
            GLFWScrollEvent sev = {
                .offset_type = GLFW_SCROLL_OFFSET_LINES,
                .y_offset = -button,
                .unscaled.y = -button,
                .keyboard_modifiers = mods,
                .source = GLFW_SCROLL_SOURCE_WHEEL,
                .timestamp = timestamp};
            const monotonic_t saved_time = current_event_time;
            current_event_time = timestamp;
            scroll_event(&sev);
            current_event_time = saved_time;
        } else if (strcmp(kind, "leave") == 0) {
            leave_event(mods);
        } else if (strcmp(kind, "enter") == 0) {
            enter_event(mods, true);
        } else if (strcmp(kind, "hide") == 0 || strcmp(kind, "show") == 0) {
            windows[0].visible = kind[0] == 's';
            update_mouse_hover_for_os_window(&osw);
        } else {
            PyErr_Format(PyExc_ValueError, "unknown kind of event: %s", kind);
            ok = false;
        }
    }
    mock_state.mouse_hover_in_window = global_state.mouse_hover_in_window;
    mock_state.grab_window_id = grab_window_id;
    memcpy(mock_state.mouse_button_pressed, osw.mouse_button_pressed, sizeof(mock_state.mouse_button_pressed));
    *w = windows[0];
    w->render_data.geometry = saved_geometry;
    w->padding = saved_padding;
    global_state.callback_os_window = saved.callback_os_window;
    global_state.mouse_hover_in_window = saved.mouse_hover_in_window;
    global_state.active_drag_in_window = saved.active_drag_in_window;
    global_state.tracked_drag_in_window = saved.tracked_drag_in_window;
    grab_window_id = saved.grab_window_id;
    mouse_cursor_shape = saved_shape;
    if (!ok || PyErr_Occurred()) return NULL;
    Py_RETURN_NONE;
}

static PyObject *
test_scale_scroll(PyObject *self UNUSED, PyObject *args) {
    PyObject *values;
    int cell_size;
    if (!PyArg_ParseTuple(args, "O!i", &PyList_Type, &values, &cell_size)) return NULL;
    double pending = 0;
    int last_dir = 0;
    PyObject *ans = PyList_New(0);
    if (!ans) return NULL;
    for (Py_ssize_t i = 0; i < PyList_GET_SIZE(values); i++) {
        const double v120 = PyFloat_AsDouble(PyList_GET_ITEM(values, i));
        if (PyErr_Occurred()) {
            Py_DECREF(ans);
            return NULL;
        }
        // ANY_MODE so that wheel_scroll_multiplier is reduced to its sign
        const int s = scale_scroll(ANY_MODE, v120, GLFW_SCROLL_OFFEST_V120, &pending, cell_size, &last_dir);
        PyObject *t = PyLong_FromLong(s);
        if (!t || PyList_Append(ans, t) != 0) {
            Py_XDECREF(t);
            Py_DECREF(ans);
            return NULL;
        }
        Py_DECREF(t);
    }
    return ans;
}

static PyObject *
test_mapped_scroll_steps(PyObject *self UNUSED, PyObject *args) {
    int offset_type;
    PyObject *values;
    if (!PyArg_ParseTuple(args, "iO!", &offset_type, &PyList_Type, &values)) return NULL;
    double pending = 0;
    int direction;
    PyObject *ans = PyList_New(PyList_GET_SIZE(values));
    if (!ans) return NULL;
    for (Py_ssize_t i = 0; i < PyList_GET_SIZE(values); i++) {
        const double v = PyFloat_AsDouble(PyList_GET_ITEM(values, i));
        PyObject *t = PyErr_Occurred() ? NULL : PyLong_FromLong(mapped_scroll_steps(offset_type, v, &pending, &direction));
        if (!t) {
            Py_DECREF(ans);
            return NULL;
        }
        PyList_SET_ITEM(ans, i, t);
    }
    return ans;
}

static PyObject *
send_mock_scroll_event_to_window(PyObject *self UNUSED, PyObject *args) {
    PyObject *capsule;
    GLFWScrollEvent ev = {0};
    int offset_type, momentum_type = GLFW_NO_MOMENTUM_DATA, source = GLFW_SCROLL_SOURCE_UNKNOWN, phase = GLFW_SCROLL_PHASE_NONE, inverted = 0;
    // The time of the event in microseconds since the wheel events mode was turned on
    long long timestamp_us = 0;
    if (!PyArg_ParseTuple(
            args,
            "O!iddi|iiipL",
            &PyCapsule_Type,
            &capsule,
            &offset_type,
            &ev.x_offset,
            &ev.y_offset,
            &ev.keyboard_modifiers,
            &momentum_type,
            &source,
            &phase,
            &inverted,
            &timestamp_us))
        return NULL;
    Window *w = PyCapsule_GetPointer(capsule, "Window");
    if (!w) return NULL;
    // Scroll state is per OS window, mock windows share this one. The window is
    // put in a tab of it so that it can be looked up by id, as for real windows.
    static OSWindow osw = {0};
    Tab tab = {.windows = w, .num_windows = 1};
    osw.tabs = &tab;
    osw.num_tabs = 1;
    osw.active_tab = 0;
    OSWindow *saved_callback_os_window = global_state.callback_os_window;
    global_state.callback_os_window = &osw;
    ev.offset_type = offset_type;
    ev.momentum_type = momentum_type;
    ev.source = source;
    ev.phase = phase;
    ev.direction_inverted = inverted;
    ev.unscaled.x = ev.x_offset;
    ev.unscaled.y = ev.y_offset;
    ev.timestamp = w->render_data.screen->mouse_events.clock_origin + timestamp_us * 1000;
    scroll_event_in_window(&osw, w, &ev, w->render_data.screen->cell_size.width, w->render_data.screen->cell_size.height);
    global_state.callback_os_window = saved_callback_os_window;
    osw.tabs = NULL;
    osw.num_tabs = 0;
    Py_RETURN_NONE;
}

static PyObject *
test_window_under_mouse(PyObject *self UNUSED, PyObject *args) {
    // Find the window under the mouse, using mouse_region(), in a mock tab.
    // windows is a sequence of (id, float_z, left, top, right, bottom,
    // space_left, space_top, space_right, space_bottom) in the order of the
    // windows array, rects a sequence of (left, top, right, bottom, border_type,
    // horizontal, owner, is_frame) border rects. Returns the id of the window under the mouse,
    // zero if none, the edges of the window border the mouse is over and
    // whether input there is blocked by the modal popup modal_window_id, if any.
    Screen *screen;
    PyObject *wspec, *rspec;
    unsigned viewport_width, viewport_height;
    double x, y;
    id_type modal_window_id = 0;
    if (!PyArg_ParseTuple(args, "O!OOIIdd|K", &Screen_Type, &screen, &wspec, &rspec, &viewport_width, &viewport_height, &x, &y, &modal_window_id)) return NULL;
    RAII_PyObject(wseq, PySequence_Fast(wspec, "windows must be a sequence"));
    if (!wseq) return NULL;
    RAII_PyObject(rseq, PySequence_Fast(rspec, "rects must be a sequence"));
    if (!rseq) return NULL;
    const Py_ssize_t num_windows = PySequence_Fast_GET_SIZE(wseq), num_rects = PySequence_Fast_GET_SIZE(rseq);
    RAII_ALLOC(Window, windows, calloc(MAX(1, num_windows), sizeof(Window)));
    RAII_ALLOC(BorderRect, rects, calloc(MAX(1, num_rects), sizeof(BorderRect)));
    if (!windows || !rects) return PyErr_NoMemory();
    for (Py_ssize_t i = 0; i < num_windows; i++) {
        Window *w = windows + i;
        WindowGeometry *g = &w->render_data.geometry;
        if (!PyArg_ParseTuple(
                PySequence_Fast_GET_ITEM(wseq, i),
                "KIIIIIIIII",
                &w->id,
                &w->float_z,
                &g->left,
                &g->top,
                &g->right,
                &g->bottom,
                &g->spaces.left,
                &g->spaces.top,
                &g->spaces.right,
                &g->spaces.bottom))
            return NULL;
        w->visible = true;
        w->render_data.screen = screen;
    }
    for (Py_ssize_t i = 0; i < num_rects; i++) {
        BorderRect *r = rects + i;
        int horizontal, is_frame;
        if (!PyArg_ParseTuple(
                PySequence_Fast_GET_ITEM(rseq, i),
                "IIIILpKp",
                &r->px.left,
                &r->px.top,
                &r->px.right,
                &r->px.bottom,
                &r->border_type,
                &horizontal,
                &r->owner,
                &is_frame))
            return NULL;
        r->horizontal = horizontal;
        r->is_frame = is_frame;
    }
    Tab tab = {.windows = windows, .num_windows = (unsigned)num_windows, .modal_window_id = modal_window_id};
    tab.border_rects.rect_buf = rects;
    tab.border_rects.num_border_rects = tab.border_rects.num_base_rects = (unsigned)num_rects;
    for (Py_ssize_t i = 0; i < num_rects; i++) {
        if (rects[i].owner) {
            tab.border_rects.num_base_rects = (unsigned)i;
            break;
        }
    }
    struct {
        FONTS_DATA_HEAD
    } fonts = {.logical_dpi_x = 72, .logical_dpi_y = 72, .fcm = {.cell_width = 10, .cell_height = 20}};
    OSWindow osw = {
        .tabs = &tab,
        .num_tabs = 1,
        .has_too_few_tabs = true,
        .fonts_data = (FONTS_DATA_HANDLE)&fonts,
        .viewport_width = viewport_width,
        .viewport_height = viewport_height,
        .mouse_x = x,
        .mouse_y = y};
    OSWindow *saved = global_state.callback_os_window;
    global_state.callback_os_window = &osw;
    MouseRegion r = mouse_region(true, true);
    const bool blocked = outside_modal_popup(&osw, &r);
    global_state.callback_os_window = saved;
    return Py_BuildValue("KIO", r.window ? r.window->id : 0, (unsigned)r.window_border, blocked ? Py_True : Py_False);
}

static PyMethodDef module_methods[] = {
    {"send_mouse_event", (PyCFunction)(void (*)(void))(send_mouse_event), METH_VARARGS | METH_KEYWORDS, NULL},
    METHODB(test_encode_mouse, METH_VARARGS),
    METHODB(test_scale_scroll, METH_VARARGS),
    METHODB(test_mapped_scroll_steps, METH_VARARGS),
    METHODB(send_mock_mouse_event_to_window, METH_VARARGS),
    METHODB(update_mock_pointer, METH_VARARGS),
    METHODB(send_mock_scroll_event_to_window, METH_VARARGS),
    METHODB(send_mock_mouse_events, METH_VARARGS),
    METHODB(mock_mouse_selection, METH_VARARGS),
    METHODB(age_mock_window_clicks, METH_VARARGS),
    METHODB(test_window_under_mouse, METH_VARARGS),
    {NULL, NULL, 0, NULL} /* Sentinel */
};

bool
init_mouse(PyObject *module) {
    PyModule_AddIntMacro(module, PRESS);
    PyModule_AddIntMacro(module, RELEASE);
    PyModule_AddIntMacro(module, DRAG);
    PyModule_AddIntMacro(module, MOVE);
    PyModule_AddIntMacro(module, MOUSE_SELECTION_DRAG_OR_NORMAL_SELECT);
    PyModule_AddIntMacro(module, MOUSE_SELECTION_NORMAL);
    PyModule_AddIntMacro(module, MOUSE_SELECTION_EXTEND);
    PyModule_AddIntMacro(module, MOUSE_SELECTION_RECTANGLE);
    PyModule_AddIntMacro(module, MOUSE_SELECTION_WORD);
    PyModule_AddIntMacro(module, MOUSE_SELECTION_LINE);
    PyModule_AddIntMacro(module, MOUSE_SELECTION_LINE_FROM_BEGIN);
    PyModule_AddIntMacro(module, MOUSE_SELECTION_LINE_FROM_POINT);
    PyModule_AddIntMacro(module, MOUSE_SELECTION_WORD_AND_LINE_FROM_POINT);
    PyModule_AddIntMacro(module, MOUSE_SELECTION_MOVE_END);
    PyModule_AddIntMacro(module, MOUSE_SELECTION_UPTO_SURROUNDING_WHITESPACE);
    PyModule_AddIntMacro(module, MOUSE_WHEEL_UP);
    PyModule_AddIntMacro(module, MOUSE_WHEEL_DOWN);
    PyModule_AddIntMacro(module, MOUSE_WHEEL_LEFT);
    PyModule_AddIntMacro(module, MOUSE_WHEEL_RIGHT);
    if (PyModule_AddFunctions(module, module_methods) != 0) return false;
    return true;
}
