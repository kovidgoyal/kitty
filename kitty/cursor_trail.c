#include <float.h>
#include "state.h"

#define WD w->render_data
#define EDGE(axis, index) ct->cursor_edge_##axis[index]
// The longest time step the trail takes in the first frame after the cursor
// moves to a different window, one frame at 60 FPS
#define WINDOW_CHANGE_MAX_STEP (MONOTONIC_T_1e9 / 60)

inline static float
norm(float x, float y) {
    return sqrtf(x * x + y * y);
}

typedef struct ndc_coords {
    float xstart, ystart, dx, dy;
} ndc_coords;

static void
update_cursor_trail_target(CursorTrail *ct, Window *w, ndc_coords g) {
    float left = FLT_MAX, right = FLT_MAX, top = FLT_MAX, bottom = FLT_MAX;
    switch (WD.screen->cursor_render_info.shape) {
        case CURSOR_BLOCK:
        case CURSOR_HOLLOW:
        case CURSOR_BEAM:
        case CURSOR_UNDERLINE: {
            const CursorRenderInfo *cri = &WD.screen->cursor_render_info;
            // The shape the cursor is drawn with, as in cell_update_uniform_block(), decides its column on a right-to-left cell
            const CursorShape drawn_shape = (cri->is_focused || OPT(cursor_shape_unfocused) == NO_CURSOR_SHAPE) ? cri->shape : OPT(cursor_shape_unfocused);
            left = g.xstart + screen_cursor_drawn_x(WD.screen, cri->x, cri->y, drawn_shape) * g.dx;
            bottom = g.ystart + (cri->y + 1) * g.dy;
            break;
        }
        default: break;
    }
    switch (WD.screen->cursor_render_info.shape) {
        case CURSOR_BLOCK:
        case CURSOR_HOLLOW:
            right = left + g.dx;
            top = bottom - g.dy;
            break;
        case CURSOR_BEAM:
            right = left + g.dx / WD.screen->cell_size.width * OPT(cursor_beam_thickness);
            top = bottom - g.dy;
            break;
        case CURSOR_UNDERLINE:
            right = left + g.dx;
            top = bottom - g.dy / WD.screen->cell_size.height * OPT(cursor_underline_thickness);
            break;
        default: break;
    }
    if (left != FLT_MAX) {
        if (EDGE(x, 0) != left || EDGE(x, 1) != right || EDGE(y, 0) != top || EDGE(y, 1) != bottom) {
            ct->target_updated = true;
            ct->window_changed = ct->window_id && ct->window_id != w->id;
            if (ct->prev_edge_valid) {
                ct->prev_cursor_edge_x[0] = EDGE(x, 0);
                ct->prev_cursor_edge_x[1] = EDGE(x, 1);
                ct->prev_cursor_edge_y[0] = EDGE(y, 0);
                ct->prev_cursor_edge_y[1] = EDGE(y, 1);
            }
        }
        ct->window_id = w->id;
        ct->prev_edge_valid = true;
        EDGE(x, 0) = left;
        EDGE(x, 1) = right;
        EDGE(y, 0) = top;
        EDGE(y, 1) = bottom;
    }
}

static void
record_cursor_move(CursorTrail *ct, monotonic_t now) {
    memmove(ct->history + 1, ct->history, sizeof(ct->history) - sizeof(ct->history[0]));
    CursorMove *m = ct->history;
    memcpy(m->from_x, ct->prev_cursor_edge_x, sizeof(m->from_x));
    memcpy(m->from_y, ct->prev_cursor_edge_y, sizeof(m->from_y));
    memcpy(m->to_x, ct->cursor_edge_x, sizeof(m->to_x));
    memcpy(m->to_y, ct->cursor_edge_y, sizeof(m->to_y));
    m->at = now;
}

static bool
should_skip_cursor_trail_update(CursorTrail *ct, ndc_coords g, OSWindow *os_window, Window *w) {
    if (os_window->live_resize.in_progress) { return true; }

    if (!WD.screen->modes.mDECTCEM && ct->opacity <= 0.0f) { return true; }

    // moving to a different window is a change of context, so always show the trail for it
    if (ct->window_changed) { return false; }

    // With shell integration, do not show the trail for moves in the output of
    // commands or for the jump to the next prompt after a command finishes.
    // Only moves are checked, so that a trail already animating, such as one
    // into a window running a command, is not cut short until the cursor moves
    // again. It is not kept animating then, as following the moving cursor
    // would keep it going for as long as the command outputs text.
    const Screen *s = WD.screen;
    if (OPT(cursor_trail_only_at_prompt) && ct->target_updated && s->linebuf == s->main_linebuf &&
        (s->command_state.running || s->command_state.finished_at != ct->command_finished_at)) {
        return true;
    }

    if ((OPT(cursor_trail_start_threshold_x) > 0 || OPT(cursor_trail_start_threshold_y) > 0) && !ct->needs_render) {
        int dx = (int)round((ct->corner_x[0] - EDGE(x, 1)) / g.dx);
        int dy = (int)round((ct->corner_y[0] - EDGE(y, 0)) / g.dy);
        if (abs(dx) <= OPT(cursor_trail_start_threshold_x) && abs(dy) <= OPT(cursor_trail_start_threshold_y)) { return true; }
    }
    return false;
}

static void
update_cursor_trail_corners(CursorTrail *ct, ndc_coords g, monotonic_t now, OSWindow *os_window, Window *w) {
    // the trail corners move towards the cursor corner at a speed proportional to their distance from the cursor corner.
    // equivalent to exponential ease out animation.
    static const int corner_index[2][4] = {{1, 1, 0, 0}, {0, 1, 1, 0}};

    // the decay time for the trail to reach 1/1024 of its distance from the cursor corner
    float decay_fast = OPT(cursor_trail_decay_fast);
    float decay_slow = OPT(cursor_trail_decay_slow);

    if (should_skip_cursor_trail_update(ct, g, os_window, w)) {
        ct->target_updated = false;
        for (int i = 0; i < 4; ++i) {
            ct->corner_x[i] = EDGE(x, corner_index[0][i]);
            ct->corner_y[i] = EDGE(y, corner_index[1][i]);
        }
    } else if (ct->updated_at < now) {
        float cursor_center_x = (EDGE(x, 0) + EDGE(x, 1)) * 0.5f;
        float cursor_center_y = (EDGE(y, 0) + EDGE(y, 1)) * 0.5f;
        float cursor_diag_2 = norm(EDGE(x, 1) - EDGE(x, 0), EDGE(y, 1) - EDGE(y, 0)) * 0.5f;
        float dt = (float)monotonic_t_to_s_double(now - ct->updated_at);

        // dot product here is used to dynamically adjust the decay speed of
        // each corner. The closer the corner is to the cursor, the faster it
        // moves.
        float dx[4], dy[4];
        float dot[4]; // dot product of "direction vector" and "cursor center to corner vector"
        for (int i = 0; i < 4; ++i) {
            dx[i] = EDGE(x, corner_index[0][i]) - ct->corner_x[i];
            dy[i] = EDGE(y, corner_index[1][i]) - ct->corner_y[i];
            if (fabsf(dx[i]) < 1e-6 && fabsf(dy[i]) < 1e-6) {
                dx[i] = dy[i] = 0.0f;
                dot[i] = 0.0f;
                continue;
            }
            dot[i] = (dx[i] * (EDGE(x, corner_index[0][i]) - cursor_center_x) + dy[i] * (EDGE(y, corner_index[1][i]) - cursor_center_y)) / cursor_diag_2 /
                     norm(dx[i], dy[i]);
        }
        float min_dot = FLT_MAX, max_dot = -FLT_MAX;
        for (int i = 0; i < 4; ++i) {
            min_dot = fminf(min_dot, dot[i]);
            max_dot = fmaxf(max_dot, dot[i]);
        }

        for (int i = 0; i < 4; ++i) {
            if ((dx[i] == 0 && dy[i] == 0) || min_dot == FLT_MAX) { continue; }

            float decay = (min_dot == max_dot) ? decay_slow : decay_slow + (decay_fast - decay_slow) * (dot[i] - min_dot) / (max_dot - min_dot);
            float step = 1.0f - exp2f(-10.0f * dt / decay);
            ct->corner_x[i] += dx[i] * step;
            ct->corner_y[i] += dy[i] * step;
        }
    }
    ct->window_changed = false;
}

static void
update_cursor_trail_opacity(CursorTrail *ct, Window *w, monotonic_t elapsed) {
    const bool cursor_trail_always_visible = false;
    if (cursor_trail_always_visible) {
        ct->opacity = 1.0f;
    } else if (WD.screen->modes.mDECTCEM) {
        ct->opacity += (float)monotonic_t_to_s_double(elapsed) / OPT(cursor_trail_decay_slow);
        ct->opacity = fminf(ct->opacity, 1.0f);
    } else {
        ct->opacity -= (float)monotonic_t_to_s_double(elapsed) / OPT(cursor_trail_decay_slow);
        ct->opacity = fmaxf(ct->opacity, 0.0f);
    }
}

static void
update_cursor_trail_needs_render(CursorTrail *ct, Window *w, ndc_coords g) {
    static const int corner_index[2][4] = {{1, 1, 0, 0}, {0, 1, 1, 0}};
    ct->needs_render = false;

    // check if any corner is still far from the cursor corner, so it should be rendered
    const float dx_threshold = g.dx / WD.screen->cell_size.width * 0.5f;
    const float dy_threshold = g.dy / WD.screen->cell_size.height * 0.5f;
    for (int i = 0; i < 4; ++i) {
        float dx = fabsf(EDGE(x, corner_index[0][i]) - ct->corner_x[i]);
        float dy = fabsf(EDGE(y, corner_index[1][i]) - ct->corner_y[i]);
        if (dx_threshold <= dx || dy_threshold <= dy) {
            ct->needs_render = true;
            break;
        }
    }
}

bool
update_cursor_trail(CursorTrail *ct, Window *w, monotonic_t now, OSWindow *os_window) {
    // remember where the trail was drawn in the previous frame, for shaders that do motion blur
    memcpy(ct->previous_corner_x, ct->corner_x, sizeof(ct->previous_corner_x));
    memcpy(ct->previous_corner_y, ct->corner_y, sizeof(ct->previous_corner_y));
    ct->target_updated = false;
    ndc_coords g = {
        .xstart = gl_pos_x((int)w->render_data.geometry.left - (int)w->render_data.crop.x, os_window->viewport_width),
        .ystart = gl_pos_y((int)w->render_data.geometry.top - (int)w->render_data.crop.y, os_window->viewport_height),
        .dx = gl_size(w->render_data.screen->cell_size.width, os_window->viewport_width),
        .dy = gl_size(w->render_data.screen->cell_size.height, os_window->viewport_height),
    };
    bool had_prev_edge = ct->prev_edge_valid;
    const id_type prev_window_id = ct->window_id;
    if (!WD.screen->paused_rendering.expires_at && OPT(cursor_trail) <= now - WD.screen->cursor->position_changed_by_client_at) {
        update_cursor_trail_target(ct, w, g);
    }
    // No frames are rendered while the terminal is idle, so the time since the
    // last frame can be arbitrarily long when the cursor moves to a different
    // window or tab. Limit the step the trail takes in the first frame after
    // such a move, otherwise the trail jumps all the way to the new cursor
    // instead of animating there. The step is not zero, so that a trail that
    // is still animating does not stop for a frame. The opacity uses the full
    // time, so that the trail still vanishes at once when moving to a window
    // with a hidden cursor.
    const monotonic_t since_last_frame = now - ct->updated_at;
    if (ct->window_changed && since_last_frame > WINDOW_CHANGE_MAX_STEP) ct->updated_at = now - WINDOW_CHANGE_MAX_STEP;

    const bool target_updated = ct->target_updated;
    update_cursor_trail_corners(ct, g, now, os_window, w);
    // Remember which command the cursor last moved after, so the first move
    // after the next one finishes can be recognized as the jump to the prompt.
    // If the cursor does not move when a command finishes, the first move at
    // the prompt is mistaken for that jump, which is rare and harmless. Also
    // remember it when the trail moves to a different window without the
    // cursor moving, such as when switching between tabs whose cursors are at
    // the same position, so the next move is checked against that window.
    if (target_updated || ct->window_id != prev_window_id) ct->command_finished_at = WD.screen->command_state.finished_at;
    // update_cursor_trail_corners() clears target_updated for moves that do not
    // start a trail, such as small ones or ones in the output of commands
    if (ct->target_updated && had_prev_edge) {
        ct->cursor_changed_at = now;
        record_cursor_move(ct, now);
    }
    update_cursor_trail_opacity(ct, w, since_last_frame);

    bool needs_render_prev = ct->needs_render;
    update_cursor_trail_needs_render(ct, w, g);

    ct->updated_at = now;

    // returning true here will cause the cells to be drawn
    return ct->needs_render || needs_render_prev;
}

#undef WD
#undef EDGE
#undef WINDOW_CHANGE_MAX_STEP
