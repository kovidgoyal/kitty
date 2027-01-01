/*
 * Copyright (C) 2017 Kovid Goyal <kovid at kovidgoyal.net>
 *
 * Distributed under terms of the GPL3 license.
 */

#pragma once
#include "data-types.h"
#include "animation.h"
#include "screen.h"
#include "monotonic.h"
#include "window_logo.h"
#include "base64.h"
#pragma GCC diagnostic push
#pragma GCC diagnostic ignored "-Wpedantic"
#include <hb.h>
#include <regex.h>
#pragma GCC diagnostic pop

#define OPT(name) global_state.opts.name
#define debug_rendering(...) \
    if (global_state.debug_rendering) { timed_debug_print(__VA_ARGS__); }
#define debug_input(...) \
    if (OPT(debug_keyboard)) { timed_debug_print(__VA_ARGS__); }
#define debug_fonts(...) \
    if (global_state.debug_font_fallback) { timed_debug_print(__VA_ARGS__); }

typedef enum { LEFT_EDGE = 1, TOP_EDGE = 2, RIGHT_EDGE = 4, BOTTOM_EDGE = 8 } Edge;
typedef enum { REPEAT_MIRROR, REPEAT_CLAMP, REPEAT_CLAMP_TO_EDGE, REPEAT_DEFAULT } RepeatStrategy;
typedef enum { WINDOW_NORMAL, WINDOW_FULLSCREEN, WINDOW_MAXIMIZED, WINDOW_MINIMIZED, WINDOW_HIDDEN } WindowState;

typedef struct UrlPrefix {
    char_type string[16];
    size_t len;
} UrlPrefix;

typedef enum AdjustmentUnit { POINT = 0, PERCENT = 1, PIXEL = 2 } AdjustmentUnit;
typedef enum UnderlineHyperlinks { UNDERLINE_ON_HOVER = 0, UNDERLINE_ALWAYS = 1, UNDERLINE_NEVER = 2 } UnderlineHyperlinks;
typedef enum ShowHyperlinkTargets {
    SHOW_HYPERLINK_TARGETS_NEVER = 0,
    SHOW_HYPERLINK_TARGETS_ALWAYS = 1,
    SHOW_HYPERLINK_TARGETS_CTRL = 2,
    SHOW_HYPERLINK_TARGETS_SHIFT = 4,
    SHOW_HYPERLINK_TARGETS_SUPER = 8,
    SHOW_HYPERLINK_TARGETS_ALT = 16
} ShowHyperlinkTargets;
typedef enum HyperlinkTargetPosition {
    HYPERLINK_TARGET_TOP = 0,
    HYPERLINK_TARGET_BOTTOM = 1,
    HYPERLINK_TARGET_BELOW = 2,
    HYPERLINK_TARGET_TOOLTIP = 3
} HyperlinkTargetPosition;

struct MenuItem {
    const char **location;
    size_t location_count;
    const char *definition;
};

typedef struct Options {
    monotonic_t visual_bell_duration, cursor_blink_interval, cursor_stop_blinking_after, click_interval;
    struct {
        monotonic_t hide_wait, unhide_wait;
        int unhide_threshold;
        bool scroll_unhide;
    } mouse_hide;
    double wheel_scroll_multiplier, touch_scroll_multiplier;
    int wheel_scroll_min_lines;
    bool pixel_scroll;
    bool enable_audio_bell;
    CursorShape cursor_shape, cursor_shape_unfocused;
    float cursor_beam_thickness;
    float cursor_underline_thickness;
    monotonic_t cursor_trail;
    float cursor_trail_decay_fast;
    float cursor_trail_decay_slow;
    color_type cursor_trail_color;
    int cursor_trail_start_threshold_x;
    int cursor_trail_start_threshold_y;
    bool cursor_trail_only_at_prompt;
    unsigned int url_style;
    unsigned int scrollback_pager_history_size;
    bool scrollback_fill_enlarged_window;
    char_type *select_by_word_characters;
    char_type *select_by_word_characters_forward;
    color_type url_color, background, foreground, active_border_color, inactive_border_color, bell_border_color, tab_bar_background, tab_bar_margin_color,
        window_title_bar_active_foreground, window_title_bar_active_background, window_title_bar_inactive_foreground, window_title_bar_inactive_background;
    struct {
        // When true redraws are paced by render frames from the windowing system
        bool sync_to_monitor;
        // The minimum time between redraws of an OS window, zero for no limit
        monotonic_t min_interval;
    } render_interval;
    struct {
        bool on_cross, on_drop;
    } focus_follows_mouse;
    struct {
        bool block, warn;
    } harden_graphics_protocol;
    unsigned int hide_window_decorations;
    bool macos_hide_from_tasks, macos_quit_when_last_window_closed, macos_window_resizable, macos_traditional_fullscreen,
        macos_fullscreen_ignore_safe_area_insets, macos_use_physical_screen_frame;
    unsigned int macos_option_as_alt;
    float macos_thicken_font;
    WindowTitleIn macos_show_window_title_in;
    char *bell_path, *bell_theme, *macos_ns_window_layer;
    float background_opacity, dim_opacity;

    ScrollbarVisibilityPolicy scrollbar;
    bool scrollbar_interactive, scrollbar_jump_on_click;
    float scrollbar_width, scrollbar_radius, scrollbar_gap, scrollbar_min_handle_height, scrollbar_hitbox_expansion;
    float scrollbar_hover_width, scrollbar_handle_opacity, scrollbar_track_opacity, scrollbar_track_hover_opacity;
    color_type scrollbar_handle_color, scrollbar_track_color;
    ProgressBarPosition progress_bar;

    float text_contrast, text_gamma_adjustment;
    bool text_old_gamma;

    char *default_window_logo;
    struct {
        char **paths;
        size_t count;
        unsigned generation;
    } background_images;
    BackgroundImageLayout background_image_layout;
    PaddingFillStrategy padding_fill_strategy;
    ImageAnchorPosition window_logo_position;
    bool background_image_linear;
    float background_tint, background_tint_gaps, window_logo_alpha;
    struct {
        float width, height;
    } window_logo_scale;

    bool dynamic_background_opacity;
    float inactive_text_alpha;
    Edge tab_bar_edge;
    int tab_title_max_length;
    DisableLigature disable_ligatures;
    bool force_ltr;
    bool confirm_quit_on_logout;
    bool resize_in_steps;
    bool close_on_child_death;
    // remap_modifier: modifier_remap[i] is the mask that the modifier at bit i
    // is presented as, or 0 to leave it alone. modifier_remap_mask is the OR of
    // all remapped source bits, used as a fast path.
    int modifier_remap[8];
    int modifier_remap_mask;
    // Bit i of wheel_mappings[button][grabbed] is set when mouse_map maps the
    // wheel with the modifiers i, button is 0 for wheel_up, 1 for wheel_down,
    // 2 for wheel_left and 3 for wheel_right
    uint64_t wheel_mappings[4][2];
    // Bit i is set when a mouse button opens the hovered URL with modifiers i.
    uint64_t url_mappings[2]; // ungrabbed, grabbed
    bool window_alert_on_bell;
    bool macos_dock_badge_on_bell;
    bool debug_keyboard;
    bool allow_hyperlinks;
    struct {
        monotonic_t on_end, on_pause;
    } resize_debounce_time;
    MouseShape pointer_shape_when_grabbed;
    MouseShape default_pointer_shape;
    MouseShape pointer_shape_when_dragging, pointer_shape_when_dragging_rectangle;
    struct {
        UrlPrefix *values;
        size_t num, max_prefix_len;
    } url_prefixes;
    char_type *url_excluded_characters;
    bool detect_urls;
    struct {
        regex_t *items;
        size_t count;
    } detect_url_regex;
    bool tab_bar_hidden;
    struct {
        unsigned padding, min_cols;
    } vertical_tab_bar;
    double font_size;
    struct {
        double outer, inner;
    } tab_bar_margin_height;
    long macos_menubar_title_max_length;
    int macos_colorspace;
    struct {
        float val;
        AdjustmentUnit unit;
    } underline_position, underline_thickness, strikethrough_position, strikethrough_thickness, cell_width, cell_height, baseline;
    ShowHyperlinkTargets show_hyperlink_targets;
    HyperlinkTargetPosition hyperlink_target_position;
    UnderlineHyperlinks underline_hyperlinks;
    int background_blur;
    long macos_titlebar_color;
    unsigned long wayland_titlebar_color;
    struct {
        struct MenuItem *entries;
        size_t count;
    } global_menu;
    bool wayland_enable_ime;
    struct {
        size_t num;
        struct {
            const char *psname;
            size_t num;
            hb_feature_t *features;
        } *entries;
    } font_features;
    struct {
        Animation *cursor, *visual_bell;
    } animation;
    unsigned undercurl_style;
    struct {
        bool bold, dim, italic, reverse, strikethrough, has_underline_color;
        // -1 to leave the underline of the text at the cursor unchanged
        int underline;
        color_type underline_color;
    } ime_preedit_style;
    struct {
        float thickness;
        int unit;
    } underline_exclusion;
    float box_drawing_scale[4];
    double momentum_scroll;
    double window_drag_tolerance;
    bool generate_256_palette;
    int drag_threshold;
    float text_fg_override_threshold;
} Options;

typedef struct WindowLogoRenderData {
    window_logo_id_t id;
    WindowLogo *instance;
    ImageAnchorPosition position;
    float alpha;
    bool using_default;
} WindowLogoRenderData;

typedef struct {
    unsigned int left, top, right, bottom;
    struct {
        unsigned int left, top, right, bottom;
    } spaces;
} WindowGeometry;

typedef struct WindowRenderData {
    ssize_t vao_idx;
    WindowGeometry geometry;
    Screen *screen;
    // When enabled, the screen can be larger than the geometry, in which case
    // only a part of it, that has the cursor, is shown. x and y are the pixels
    // of the screen to the left of and above that part, see update_crop().
    struct {
        bool enabled;
        unsigned x, y;
        // The first shown cell, when not scrolled back
        unsigned column, line;
    } crop;
} WindowRenderData;

bool update_crop(WindowRenderData *d, unsigned cell_width, unsigned cell_height);

typedef struct Click {
    monotonic_t at;
    int button, modifiers;
    double x, y;
    unsigned long num;
} Click;

#define CLICK_QUEUE_SZ 3
typedef struct ClickQueue {
    Click clicks[CLICK_QUEUE_SZ];
    unsigned int length;
} ClickQueue;

typedef struct MousePosition {
    unsigned cell_x, cell_y;
    double global_x, global_y;
    bool in_left_half_of_cell;
} MousePosition;

typedef struct PendingClick {
    id_type window_id;
    int button, count, modifiers;
    bool grabbed;
    monotonic_t at;
    MousePosition mouse_pos;
    unsigned long press_num;
    double radius_for_multiclick;
} PendingClick;


typedef struct WindowBarData {
    unsigned width, height, requested_width;
    bool fit_to_text;
    uint8_t *buf;
    PyObject *last_drawn_title_object_id;
    hyperlink_id_type hyperlink_id_for_title_object;
    bool needs_render;
} WindowBarData;

typedef struct PendingEntry {
    char *buf;
    size_t header_sz;
    size_t data_sz;
    bool as_base64;
    uint32_t client_id;
} PendingEntry;

typedef struct PendingData {
    PendingEntry *items;
    size_t count, capacity;
} PendingData;

typedef struct DirHandle {
    char *path;     /* absolute path of the directory (malloc'd) */
    char **entries; /* array of entry names (each malloc'd) */
    size_t num_entries;
    uint32_t id; /* handle id, 1-based; 0 = invalid */
} DirHandle;

typedef enum { DRAG_SOURCE_NONE, DRAG_SOURCE_BEING_BUILT, DRAG_SOURCE_STARTED, DRAG_SOURCE_DROPPED } DragSourceState;

typedef struct DragRemoteItem {
    int type;        // 0 regular file, 1 symlink, otherwise directory
    int fd_plus_one; // for regular files
    int top_level_parent_dir_fd_plus_one;
    uint8_t *data; // for symlink targets and directory listing
    size_t data_sz, data_capacity;
    struct DragRemoteItem *children; // for directories
    size_t children_sz;
    char *dir_entry_name;
    base64_state base64_state;
    bool started, waiting_for_completion, completed;
    struct DragRemoteItem *parent;
} DragRemoteItem;

typedef struct Window {
    id_type id;
    bool visible;
    // Non-zero for floating windows, their position in the stacking order of
    // the floating windows in their tab, see set_floating_windows(). Floating
    // windows are kept after all other windows in the windows array of a tab.
    unsigned float_z;
    // The background opacity of a floating window
    float float_opacity;
    PyObject *title;
    WindowRenderData render_data;
    WindowRenderData window_title_render_data;
    WindowLogoRenderData window_logo;
    MousePosition mouse_pos;
    struct {
        unsigned int left, top, right, bottom;
    } padding;
    // Compensatory padding arising from the window size not being an exact
    // multiple of the cell size. This is the innermost slice of the padding,
    // adjacent to the cells, and (when padding_fill_strategy is
    // neighboring_cell) is colored to match the neighboring cell by the padding
    // shader rather than being drawn in the background color.
    struct {
        unsigned int left, top, right, bottom;
    } size_mismatch_padding;
    ClickQueue click_queues[8];
    monotonic_t last_drag_scroll_at;
    // When the user last pressed a key or mouse button in this window, zero if never
    monotonic_t last_user_input_at;
    uint32_t last_special_key_pressed;
    WindowBarData title_bar_data, url_target_bar_data;
    // A message for the user shown at the top of the window until it expires
    struct {
        WindowBarData bar;
        PyObject *text; // NULL when there is none
        monotonic_t expires_at;
    } banner;
    id_type redirect_keys_to_overlay;
    struct {
        bool enabled;
        void *key_data;
        size_t count, capacity;
    } buffered_keys;
    struct {
        PendingClick *clicks;
        size_t num, capacity;
    } pending_clicks;
    struct {
        double thumb_top, thumb_bottom;
        bool is_dragging;
        double drag_start_y;
        double drag_start_scrolled_by;
        unsigned int drag_last_scrolled_by;
        bool is_hovering;
    } scrollbar;
    struct {
        bool wanted, hovered, dropped, is_remote_client;
        uint32_t client_id;
        char *registered_mimes;
        char *uri_list;
        size_t uri_list_sz;
        PendingData pending;

        const char **offerred_mimes;
        size_t num_offerred_mimes, offered_mimes_total_size;

        char *accepted_mimes;
        size_t accepted_mimes_sz;
        int accepted_operation, allowed_operations;
        // The drop this window received, see drop_dest.drop_generation, and the
        // operations the drag source allowed for it
        uint64_t drop_generation;
        int source_operations_at_drop;
        bool accept_in_progress;
        char *getting_data_for_mime;

        DirHandle *dir_handles;
        size_t num_dir_handles, dir_handles_capacity;
        uint32_t next_dir_handle_id;

        int file_fd_plus_one;          /* open file descriptor + 1 for chunked file send, 0 when none */
        monotonic_t last_file_send_at; /* time of last successful file chunk write */
        id_type file_send_timer;       /* pending file-send retry timer, 0 = none */

        struct {
            int32_t cell_x, cell_y; /* x= and y= keys from request */
            int32_t pixel_y;        /* Y= key from request (dir handle) */
        } data_requests[128];
        size_t num_data_requests;
        int32_t current_request_x, current_request_y, current_request_Y;
    } drop;
    struct {
        bool can_offer, is_remote_client;
        struct {
            index_type x, y;
            enum { POTENTIAL_DRAG_NONE, POTENTIAL_DRAG_URL, POTENTIAL_DRAG_SELECTION } type;
        } potential_drag;
        struct {
            double x, y;
            monotonic_t at;
        } initial_left_press;
        char *mimes_buf;
        size_t num_mimes, bufsz;
        size_t total_remote_data_size;
        struct {
            const char *mime_type;
            uint8_t *optional_data;
            size_t data_size, data_capacity;
            base64_state base64_state;
            bool data_decode_initialized, is_uri_list, requested_remote_files, data_requested_from_client;
            int fd_plus_one;
            char **uri_list;
            size_t num_uris;
            DragRemoteItem *remote_items;
            size_t num_remote_items;
            DragRemoteItem *currently_open_subdir;
        } *items;
        struct {
            int width, height, fmt, opacity;
            uint8_t *data;
            size_t sz, capacity;
            bool started;
            base64_state base64_state;
        } images[16];
        size_t pre_sent_total_sz, images_sent_total_sz;
        unsigned img_idx;
        int allowed_operations;
        DragSourceState state;
        PendingData pending;
        uint32_t client_id;
        char *base_dir_for_remote_items;
        int base_dir_fd_plus_one;
        struct {
            size_t uri_item_idx;
            DragRemoteItem ri;
        } *file_promises;
        size_t file_promises_count, file_promises_capacity;
    } drag_source;
} Window;

typedef struct BorderRect {
    float left, top, right, bottom;
    struct {
        unsigned left, top, right, bottom;
    } px;
    uint32_t color;
    long long border_type;
    bool horizontal;
    unsigned radius, thickness;
    // The id of the floating window this rect belongs to, zero for all other rects
    id_type owner;
    // The frame of a floating window, which draws its shadow, padding and
    // border, see frame.slang. The fields below are used only for frames.
    bool is_frame;
    unsigned style;
    struct {
        int left, top, right, bottom;
    } hole;
    unsigned shadow_blur;
    int shadow_dx, shadow_dy;
    color_type shadow_color;
    float shadow_opacity;
} BorderRect;

typedef struct BorderRects {
    BorderRect *rect_buf;
    unsigned int num_border_rects, capacity;
    unsigned int num_rounded_rects;
    // The rects not belonging to floating windows, these come first in rect_buf,
    // followed by the rects of each floating window, contiguously
    unsigned int num_base_rects;
    bool is_dirty;
    ssize_t vao_idx;
} BorderRects;

#define CURSOR_TRAIL_HISTORY_SIZE 8

typedef struct CursorMove {
    float from_x[2], from_y[2]; // cursor edges (NDC) before the move
    float to_x[2], to_y[2];     // cursor edges (NDC) after the move
    monotonic_t at;             // zero for an unused entry
} CursorMove;

typedef struct CursorTrail {
    bool needs_render;
    bool target_updated;             // set when cursor moves to a new cell; consumed by child-monitor to fire shader events
    bool prev_edge_valid;            // true once cursor_edge_* has been set at least once
    bool window_changed;             // set when the most recent cursor move was into a different window
    id_type window_id;               // the window whose cursor the trail last followed
    monotonic_t command_finished_at; // command_state.finished_at observed at the last cursor move or window change
    monotonic_t updated_at;
    monotonic_t cursor_changed_at; // time of most recent cursor position change (for custom shaders)
    float opacity;
    float corner_x[4];
    float corner_y[4];
    float previous_corner_x[4]; // corner_x as of the previous frame
    float previous_corner_y[4]; // corner_y as of the previous frame
    float cursor_edge_x[2];
    float cursor_edge_y[2];
    float prev_cursor_edge_x[2];                   // cursor_edge_x before the most recent cursor move
    float prev_cursor_edge_y[2];                   // cursor_edge_y before the most recent cursor move
    CursorMove history[CURSOR_TRAIL_HISTORY_SIZE]; // recent cursor moves that started a trail, most recent first
} CursorTrail;

typedef struct Tab {
    id_type id;
    unsigned int active_window, num_windows, capacity;
    // The floating window that is a modal popup, it gets all input to its OS
    // window while this tab is active, see modal_window_id()
    id_type modal_window_id;
    // The window whose title is the title of the tab and OS window, when it is
    // not the active window, see title_window_for_tab()
    id_type title_window_id;
    Window *windows;
    BorderRects border_rects;
    CursorTrail cursor_trail;
} Tab;

enum RENDER_STATE { RENDER_FRAME_NOT_REQUESTED, RENDER_FRAME_REQUESTED, RENDER_FRAME_READY };
// How long to wait for a requested render frame before assuming it is lost, or
// on Wayland, that the compositor is withholding frames because the window is hidden
#define RENDER_FRAME_STALL_TIMEOUT (250 * MONOTONIC_T_1e6)
typedef enum { NO_CLOSE_REQUESTED, CONFIRMABLE_CLOSE_REQUESTED, CLOSE_BEING_CONFIRMED, IMPERATIVE_CLOSE_REQUESTED } CloseRequest;
// What caused kitty to quit, reported to on_close watchers
typedef enum { QUIT_CAUSE_NONE, QUIT_CAUSE_ACTION, QUIT_CAUSE_OS_REQUEST, QUIT_CAUSE_LOGOUT, QUIT_CAUSE_SIGNAL, QUIT_CAUSE_FATAL_ERROR } QuitCause;

typedef struct LiveResizeInfo {
    monotonic_t last_resize_event_at;
    bool in_progress;
    bool from_os_notification;
    bool os_says_resize_complete;
    unsigned int width, height, num_of_resize_events;
} LiveResizeInfo;

typedef struct WindowChromeState {
    color_type color;
    bool use_system_color;
    unsigned system_color;
    int background_blur;
    unsigned hide_window_decorations;
    bool show_title_in_titlebar;
    bool resizable;
    int macos_colorspace;
    float background_opacity;
} WindowChromeState;

typedef struct BackgroundImageRenderSettings {
    struct {
        unsigned width, height;
    } os_window;
    unsigned instance_id;
    BackgroundImageLayout layout;
    bool linear;
    uint32_t bgcolor;
    float opacity;
} BackgroundImageRenderSettings;

#define MAX_CUSTOM_SHADER_GROUPS 16
// Passed to the custom shader pipeline as a preprocessor define by slang.py
#define POINTER_MAP_SIZE 64
// The layout of the texture describing the visible windows passed to custom
// shaders, must match KITTY_WINDOW_TEXELS and KITTY_WINDOWS_PER_ROW in
// shaders/custom/types.slang. Each window is described by
// CUSTOM_SHADER_WINDOW_TEXELS consecutive uint32 texels.
#define CUSTOM_SHADER_WINDOW_TEXELS 16
#define CUSTOM_SHADER_WINDOWS_PER_ROW 64

// Summary of the custom shader animation state machine, cached once per frame
// so the renderer can decide whether a new frame is needed without walking the
// pipeline. Both deadlines use MONOTONIC_T_MAX as their "nothing to do"
// sentinel, so this must never be left zero initialized -- see
// init_shader_animation_state().
typedef struct ShaderAnimState {
    bool has_active_shaders; // at least one group will draw this frame
    monotonic_t min_step;    // smallest animation_step across active groups, MONOTONIC_T_MAX if none want periodic redraws
    monotonic_t next_end_at; // earliest expiry of a duration bounded active animation, MONOTONIC_T_MAX if none
} ShaderAnimState;

typedef struct ShaderGroupAnimState {
    bool active;
    monotonic_t started_at;
    // When animation_progress would have been zero, before applying the
    // easing curve, had it been rising since then without interruption
    monotonic_t ramp_started_at;
    // Non-zero while the group is active only to play its animation in
    // reverse after being stopped, the time at which that finishes
    monotonic_t reverse_ends_at;
    // How many more times to play the animation forwards and in reverse
    // after the current reverse finishes
    unsigned loops_left;
    // true while playing the animation forwards in one of those loops
    bool looping;
} ShaderGroupAnimState;

typedef enum {
    SHADER_ANIM_EVENT_POINTER_LEFT_BUTTON_PRESS,
    SHADER_ANIM_EVENT_OS_WINDOW_FOCUS_IN,
    SHADER_ANIM_EVENT_OS_WINDOW_FOCUS_OUT,
    SHADER_ANIM_EVENT_WINDOW_FOCUS_IN,
    SHADER_ANIM_EVENT_WINDOW_FOCUS_OUT,
    SHADER_ANIM_EVENT_TAB_CHANGE,
    SHADER_ANIM_EVENT_BELL_IN_WINDOW,
    SHADER_ANIM_EVENT_USER_ACTIVITY,
    SHADER_ANIM_EVENT_USER_IDLE,
    SHADER_ANIM_EVENT_CURSOR_TRAIL_MOVE,
    SHADER_ANIM_EVENT_CURSOR_TRAIL_STOP,
    SHADER_ANIM_EVENT_COMMAND_START,
    SHADER_ANIM_EVENT_COMMAND_FINISH,
    SHADER_ANIM_EVENT_ALTERNATE_SCREEN_ENTER,
    SHADER_ANIM_EVENT_ALTERNATE_SCREEN_EXIT,
    SHADER_ANIM_EVENT_PROGRESS_START,
    SHADER_ANIM_EVENT_PROGRESS_STOP,
    NUM_SHADER_ANIM_EVENTS
} ShaderAnimationEvent;
// Events named by the pipeline itself, with the user: prefix, and fired by the
// shader_event action occupy the bits above the builtin events
#define SHADER_ANIM_FIRST_USER_EVENT 20
_Static_assert(NUM_SHADER_ANIM_EVENTS <= SHADER_ANIM_FIRST_USER_EVENT, "Too many builtin shader animation events");
#define MAX_SHADER_ANIM_USER_EVENTS (64 - SHADER_ANIM_FIRST_USER_EVENT)
#define MAX_SHADER_ANIM_USER_EVENT_NAME_LEN 63
// Bitmask of ShaderAnimationEvent values and user events
typedef uint64_t ShaderAnimEventMask;

typedef struct OSWindow {
    void *handle;
    gpu_surface_t gpu_surface;
    id_type id;
    monotonic_t created_at;
    struct {
        int x, y, w, h;
        bool is_set, was_maximized;
    } before_fullscreen;
    // The last size the OS Window had while not fullscreen. Unlike before_fullscreen
    // this is also up to date when something other than kitty made it fullscreen.
    struct {
        int w, h;
    } windowed_size;
    // The same for the position, only tracked on X11
    struct {
        int x, y;
        bool is_set, check_scheduled;
        monotonic_t moved_at;
    } windowed_position;
    // The message shown when software rendering is used, see draw_software_rendering_banner()
    struct {
        monotonic_t shown_at;
        bool shown, done;
    } software_rendering_banner;
    int viewport_width, viewport_height, window_width, window_height;
    double viewport_x_ratio, viewport_y_ratio;
    Tab *tabs;
    struct {
        size_t global_bg_images_idx;
        BackgroundImage *override;
        BackgroundImageLayout layout;
        bool no_image;
        bool has_layout;
    } background_image;
    struct {
        gpu_render_target_t framebuffer_id;
        uint32_t attached_texture_generation;
        gpu_render_target_t extra_fbo_id;
        uint32_t extra_fbo_generation;
        gpu_render_target_t fbo_a_id;
        uint32_t fbo_a_generation;
        gpu_render_target_t fbo_b_id;
        uint32_t fbo_b_generation;
    } indirect_output;
    gpu_texture_t persist_texture_id;
    gpu_render_target_t persist_fbo_id;
    int persist_texture_width, persist_texture_height;
    // The size of the top left area of the persist texture that holds content written by shaders
    int persist_valid_width, persist_valid_height;
    unsigned int active_tab, num_tabs, capacity, last_active_tab, last_num_tabs, last_active_window_id;
    bool focused_at_last_render, needs_render, needs_layers;
    unsigned keep_rendering_till_swap;
    WindowRenderData tab_bar_render_data;
    WindowRenderData key_hint_render_data;
    struct {
        color_type left, right;
    } tab_bar_edge_color;
    bool tab_bar_data_updated;
    bool is_focused;
    // The windows may have moved under the mouse, see update_mouse_hover_for_os_window()
    bool needs_mouse_hover_update;
    bool bell_attention_requested;
    monotonic_t cursor_blink_zero_time, last_mouse_activity_at, mouse_activate_deadline;
    bool user_is_idle;
    int mouse_show_threshold;
    bool has_received_cursor_pos_event;
    double mouse_x, mouse_y;
    double mouse_left_press_x, mouse_left_press_y;
    bool mouse_button_pressed[32];
    bool has_too_few_tabs;
    PyObject *window_title;
    bool disallow_title_changes, title_is_overriden;
    bool viewport_size_dirty, viewport_updated_at_least_once;
    monotonic_t viewport_resized_at;
    LiveResizeInfo live_resize;
    bool has_pending_resizes, shown_once, ignore_resize_events;
    unsigned int redraw_count;
    WindowChromeState last_window_chrome;
    struct {
        float alpha;
        bool os_forces_opaque, supports_transparency;
    } background_opacity;
    FONTS_DATA_HANDLE fonts_data;
    id_type temp_font_group_id;
    enum RENDER_STATE render_state;
    monotonic_t last_render_frame_received_at, render_frame_requested_at, last_rendered_at;
    monotonic_t last_slow_render_at; // when a frame last took long to draw after its refresh, including parsing the output for it
    // Whether to wake up the main loop when the next render frame arrives, as
    // something is waiting for it, see is_render_deferred_by_frame_pacing()
    bool tick_on_render_frame;
    // Wait for the rest of the frame period if rendering is needed within a frame of the last render which did not request one
    bool pace_next_render;
    unsigned num_quick_renders; // since the last pause of more than a frame
    // Whether a stall in the delivery of render frames has been reported since
    // the last render frame was received, see no_render_frame_received_recently()
    bool render_frame_stall_reported;
    uint64_t render_calls;
    uint32_t frame_counter;
    id_type last_focused_counter;
    CloseRequest close_request;
    bool is_layer_shell, hide_on_focus_loss;
    struct {
        int x, y;
    } last_drag_event;
    struct {
        double pending_pixels_x, pending_pixels_y;
        int last_v120_dir_x, last_v120_dir_y;
        // mouse_map wheel state: the partial steps and the window, modifiers
        // and mouse mode they belong to, and whether the current gesture fired
        // a mapping, so that its momentum is swallowed. mapped_last_event_at
        // bounds the gesture in time, as there is no end-of-gesture event for a
        // classic wheel.
        double mapped_pending_pixels_x, mapped_pending_pixels_y;
        id_type mapped_window_id;
        int mapped_modifiers;
        monotonic_t mapped_last_event_at;
        bool mapped_gesture, mapped_grabbed;
        // Detailed wheel event reporting: the fractions of the reported
        // deltas not yet sent and the window and unit they belong to
        double reported_remainder_x, reported_remainder_y;
        id_type reported_window_id;
        int reported_unit;
    } scroll;
    ShaderAnimEventMask shader_anim_event_registry;
    id_type last_bell_window_id; // ID of the most recent window that received a bell event
    // Whether any visible window in the active tab was showing a progress bar at the last check
    bool progress_bar_visible;
    // The texture describing the visible windows for custom shaders, see CUSTOM_SHADER_WINDOW_TEXELS
    struct {
        gpu_texture_t texture;
        uint32_t height;       // in rows of CUSTOM_SHADER_WINDOWS_PER_ROW windows
        uint32_t *uploaded;    // the texels last uploaded to texture
        size_t uploaded_count; // number of windows in uploaded
    } shader_windows;
    // Time up to which command and alternate screen changes in the active window have been turned into shader events
    monotonic_t screen_state_checked_at;
    ShaderGroupAnimState shader_group_anim[MAX_CUSTOM_SHADER_GROUPS];
    ShaderAnimState shader_anim;
    struct {
        // POINTER_MAP_SIZE x POINTER_MAP_SIZE (x, y) pairs, rows from the bottom up, in viewport UV
        float *data;
        int viewport_width, viewport_height;
        unsigned pipeline_generation;
        // Bitmask of the groups whose pointer_map() functions data was computed
        // from, zero when there are none and so pointer events are not moved
        uint32_t groups;
        // Render target, belonging to the context of this OS Window, for the
        // pointer map texture shared by all OS Windows
        gpu_render_target_t framebuffer_id;
    } pointer_map;
} OSWindow;

static inline float
effective_os_window_alpha(OSWindow *w) {
    return (!w->background_opacity.supports_transparency || w->background_opacity.os_forces_opaque) ? 1.f : w->background_opacity.alpha;
}

// The opacity of the background of a window: floating windows have their own,
// which is applied when blending them over the windows below them, so it does
// not depend on the OS window supporting transparency
static inline float
window_background_alpha(OSWindow *osw, const Window *w) {
    return (w && w->float_z) ? w->float_opacity : effective_os_window_alpha(osw);
}

typedef struct GlobalState {
    Options opts;

    id_type os_window_id_counter, tab_id_counter, window_id_counter;
    PyObject *boss;
    struct {
        BackgroundImage **images;
        size_t count, entries_attempted;
        unsigned generation;
    } background_images;
    OSWindow *os_windows;
    size_t num_os_windows, capacity;
    // Incremented whenever OS Windows are added to or removed from os_windows, which can move all of them, see OSWindowRef
    uint64_t os_windows_generation;
    OSWindow *callback_os_window;
    bool is_wayland, is_apple;
    bool has_render_frames;
    bool debug_rendering, debug_font_fallback;
    bool has_pending_resizes, has_pending_closes;
    bool parsing_input;
    bool check_for_active_animated_images;
    struct {
        double x, y;
    } default_dpi;
    id_type active_drag_in_window, tracked_drag_in_window, mouse_hover_in_window, active_drag_resize;
    int active_drag_button, tracked_drag_button;
    int mods_at_last_key_or_button_event;
    CloseRequest quit_request;
    QuitCause quit_cause;
    struct {
        bool requested;
        monotonic_t at;
    } logout_quit;
    bool redirect_mouse_handling;
    // Set once an IME composition has been seen, see sync_ime_position_with_cursor()
    bool ime_used;
    WindowLogoTable *all_window_logos;
    bool supports_framebuffer_srgb;
    // Rendering is done on the CPU, see the software value of the gpu_driver option
    bool software_rendering;
    PyObject *options_object;

    struct {
        PyObject *data, *self_drag_data;
        id_type os_window_id, client_window_data_request;
        double x, y;
        size_t num_left;
        bool drop_has_happened;
        int allowed_ops;
        // Incremented for every drop so that finishing a drop that has been
        // superseded by a newer one does not finish the newer one
        uint64_t drop_generation;
    } drop_dest;

    struct {
        bool is_active, was_dropped, was_canceled, needs_toplevel_on_wayland;
        id_type from_window, from_os_window;
        char *accepted_mime_type;
        int action, thumbnail_idx;
        // The action the drop target reported it performed, valid only if final_action_confirmed
        int final_action;
        bool final_action_confirmed;
        PyObject *drag_data, *thumbnails;
    } drag_source;
    struct {
        id_type os_window, window;
        char callback[32];
        bool include_tab_bar;
        double scale;
        unsigned max_width;
        bool no_scaling;
    } thumbnail_callback;
    struct {
        id_type id;
        bool drag_started;
        double x, y;
    } tab_being_dragged;
    struct {
        id_type id;
        bool drag_started;
        double x, y;
    } window_being_dragged;
    // Textures shared by all OS Windows, each of which renders into them with
    // render targets of its own, see OSWindow.indirect_output and
    // OSWindow.pointer_map for the pointer map texture. With OpenGL,
    // render targets belong to the context they were created in, so they must
    // never be global.
    struct {
        gpu_texture_t texture_id;
        uint32_t texture_generation;
        int width, height;
        gpu_texture_t extra_texture_id;
        gpu_texture_t texture_a_id;
        gpu_texture_t texture_b_id;
    } layers_render_texture;
} GlobalState;

extern GlobalState global_state;

#define call_boss(name, ...)                                                          \
    if (global_state.boss) {                                                          \
        PyObject *cret_ = PyObject_CallMethod(global_state.boss, #name, __VA_ARGS__); \
        if (cret_ == NULL) {                                                          \
            PyErr_Print();                                                            \
        } else Py_DECREF(cret_);                                                      \
    }

static inline void
sprite_index_to_pos(unsigned idx, unsigned xnum, unsigned ynum, unsigned *x, unsigned *y, unsigned *z) {
    // The two high bits are flags, see SPRITE_INDEX_MASK
    div_t r = div(idx & 0x3fffffff, ynum * xnum), r2 = div(r.rem, xnum);
    *z = r.quot;
    *y = r2.quot;
    *x = r2.rem;
}


// How long the message shown when software rendering is used stays up
#define SOFTWARE_RENDERING_BANNER_DURATION s_double_to_monotonic_t(5.0)
// Initialize the GPU driver, returns false on failure, with the error available from gpu_last_error()
bool initialize_gpu(void);
void free_vao(ssize_t vao_idx);
void free_layers_render_texture(void);
void free_render_targets_for_os_window(OSWindow *w);
void create_render_targets_for_os_window(OSWindow *w);
void recreate_gpu_resources_for_os_window(OSWindow *w);
void free_pointer_map_texture(void);
void cleanup_shader_resources_on_terminate(void);
bool remove_os_window(id_type os_window_id);
void release_gpu_resources_for_os_window(OSWindow *w);
gpu_surface_t make_os_window_context_current(OSWindow *w);
void set_os_window_size(OSWindow *os_window, int x, int y);
void get_os_window_size(OSWindow *os_window, int *w, int *h, int *fw, int *fh);
void get_os_window_pos(OSWindow *os_window, int *x, int *y);
void set_os_window_pos(OSWindow *os_window, int x, int y);
void get_os_window_content_scale(OSWindow *os_window, double *xdpi, double *ydpi, float *xscale, float *yscale);
void update_os_window_references(void);
void mark_os_window_for_close(OSWindow *w, CloseRequest cr);
void update_os_window_viewport(OSWindow *window, bool notify_boss);
bool should_os_window_be_rendered(OSWindow *w);
bool is_os_window_potentially_visible(OSWindow *w);
void update_os_window_visibility_reports(OSWindow *w);
void wakeup_main_loop(void);
bool make_window_context_current(id_type);
void hide_mouse(OSWindow *w);
bool is_mouse_hidden(OSWindow *w);
void destroy_os_window(OSWindow *w);
void focus_os_window(OSWindow *w, bool also_raise, const char *activation_token);
void run_with_activation_token_in_os_window(OSWindow *w, PyObject *callback);
void set_os_window_title(OSWindow *w, const char *title);
OSWindow *os_window_for_kitty_window(id_type);
OSWindow *os_window_for_id(id_type);
OSWindow *add_os_window(void);

// A reference to an OS Window that remains valid across calls into Python, which can add or remove OS Windows, moving the
// others in global_state.os_windows
typedef struct OSWindowRef {
    OSWindow *os_window;
    id_type id;
    uint64_t generation;
} OSWindowRef;

static inline OSWindowRef
os_window_ref(OSWindow *w) {
    return (OSWindowRef){.os_window = w, .id = w->id, .generation = global_state.os_windows_generation};
}

// The OS Window referred to, looked up again only if OS Windows were added or removed since the reference was made. NULL
// if it was removed.
static inline OSWindow *
os_window_deref(OSWindowRef r) {
    if (LIKELY(r.generation == global_state.os_windows_generation)) return r.os_window;
    return os_window_for_id(r.id);
}

OSWindow *current_os_window(void);
void os_window_regions(const OSWindow *, Region *main, Region *tab_bar);
bool drag_scroll(Window *, OSWindow *);
void draw_borders(BorderRects *, unsigned start, unsigned count, color_type, unsigned int, bool, OSWindow *w, const Window *floating_window);
void draw_rounded_borders(BorderRects *, unsigned start, unsigned count, color_type, unsigned int, bool, OSWindow *, const Window *floating_window);
ssize_t create_cell_vao(void);
ssize_t create_border_vao(void);
void bind_shader_globals_to_current_context(void);
void upload_gamma_lut(void);
bool send_cell_data_to_gpu(ssize_t, Screen *, OSWindow *);
void draw_cells(const WindowRenderData *, OSWindow *, bool, bool, bool, Window *, const Window *, monotonic_t);
bool update_cursor_trail(CursorTrail *ct, Window *w, monotonic_t now, OSWindow *os_window);
void send_image_to_gpu(gpu_texture_t *, const void *, int32_t, int32_t, bool, bool, bool, RepeatStrategy);
void send_indexed_image_to_gpu(gpu_texture_t *, const void *, int32_t, int32_t, unsigned, bool);
void send_sprite_to_gpu(FONTS_DATA_HANDLE fg, sprite_index, pixel *, sprite_index);
void blank_canvas(float, color_type, bool);
void blank_os_window(OSWindow *);
void set_os_window_chrome(OSWindow *w);
FONTS_DATA_HANDLE load_fonts_data(double, double, double);
void send_prerendered_sprites_for_window(OSWindow *w);
#ifdef __APPLE__
#include "cocoa_window.h"
#endif
void request_frame_render(OSWindow *w);
void request_tick_callback(void);
void apply_render_interval_to_os_window(OSWindow *w);
#ifndef __APPLE__
monotonic_t os_window_frame_period(OSWindow *w);
#endif
typedef void (*timer_callback_fun)(id_type, void *);
typedef void (*tick_callback_fun)(void *);
id_type add_main_loop_timer(monotonic_t interval, bool repeats, timer_callback_fun callback, void *callback_data, timer_callback_fun free_callback);
void remove_main_loop_timer(id_type timer_id);
void update_main_loop_timer(id_type timer_id, monotonic_t interval, bool enabled);
void run_main_loop(tick_callback_fun, void *);
void stop_main_loop(void);
void on_os_window_font_size_change(OSWindow *window, double new_sz);
void set_os_window_title_from_window(Window *w, OSWindow *os_window);
void update_os_window_title(OSWindow *os_window);
void fake_scroll(Window *w, int amount, bool upwards);
Window *window_for_window_id(id_type kitty_window_id);
bool mouse_open_url(Window *w);
bool mouse_set_last_visited_cmd_output(Window *w);
bool mouse_select_cmd_output(Window *w);
bool move_cursor_to_mouse_if_at_shell_prompt(Window *w);
void mouse_selection(Window *w, int code, int button);
const char *format_mods(unsigned mods);
void dispatch_pending_clicks(id_type, void *);
void send_pending_click_to_window(Window *, int);
void get_platform_dependent_config_values(void *glfw_window);
bool draw_window_title(double, double, const char *text, color_type fg, color_type bg, uint8_t *output_buf, size_t width, size_t height, size_t *actual_width);
uint8_t *draw_single_ascii_char(const char ch, size_t *result_width, size_t *result_height);
bool is_os_window_fullscreen(OSWindow *);
bool is_os_window_fullscreen_pending(OSWindow *);
void get_geometry_before_fullscreen(OSWindow *, int *x, int *y, int *width, int *height);
void update_ime_focus(OSWindow *osw, bool focused);
void update_ime_input(OSWindow *osw, bool enabled);
void update_ime_input_for_window(id_type window_id, bool enabled);
void update_ime_position(Window *w, Screen *screen);
bool update_ime_position_for_window(id_type window_id, bool force, int update_focus);
void update_ime_state_in_os_window(OSWindow *osw, Window *window, int update_focus);
void set_ignore_os_keyboard_processing(bool enabled);
void push_modifier_remap_to_glfw(void);
bool set_wheel_mappings(PyObject *py_opts, Options *opts);
bool set_url_mappings(PyObject *py_opts, Options *opts);
void update_menu_bar_title(PyObject *title UNUSED);
void change_live_resize_state(OSWindow *, bool);
bool render_os_window(OSWindow *w, monotonic_t now, bool scan_for_animated_images, bool ignore_frame_pacing);
void update_mouse_pointer_shape(void);
void update_mouse_hover_for_os_window(OSWindow *os_window);
// Ends the grab of the mouse by a window that was reported a press, reporting
// the releases of the held buttons, for when their releases will not be delivered
void cancel_mouse_grab(void);
void update_pointer_shape_for_kitty_window(id_type kitty_window_id);
bool update_link_hover_for_modifiers(int old_mods, int new_mods);
void link_hover_cleared_by_output(Screen *screen);
void adjust_window_size_for_csd(OSWindow *w, int width, int height, int *adjusted_width, int *adjusted_height);
void dispatch_buffered_keys(Window *w);
void free_buffered_keys(Window *w);
bool screen_needs_rendering_in_layers(OSWindow *os_window, Window *w, Screen *screen);
void setup_os_window_for_rendering(OSWindow *, Tab *, Window *, bool, monotonic_t);
void draw_cursor_trail_if_needed(Tab *, Window *active_window);
monotonic_t update_custom_shader_animations(ShaderAnimEventMask event_mask, monotonic_t now, OSWindow *os_window);
void init_shader_animation_state(OSWindow *os_window);
// Whether kitty draws its own progress bars, it does not when they are hidden or
// replaced by the custom shader pipeline, as that subscribes to progress-start
bool builtin_progress_bar_enabled(void);
// Whether frames must be rendered to animate the progress bar of the screen,
// by kitty or by custom shaders
bool progress_bar_is_animating(const Screen *screen, monotonic_t now);

// Records an OS window focus change for the custom shader animation state
// machine. The pending events are only consumed when the OS window is next
// rendered, which can be much later, for instance, when the window is hidden
// or occluded. So a focus change replaces any pending opposite focus change
// rather than accumulating with it, as both together would be indistinguishable
// from simultaneous events, where focus-out wins.
static inline void
record_os_window_focus_change_for_shaders(OSWindow *osw, bool focused) {
    const ShaderAnimEventMask in = (1u << SHADER_ANIM_EVENT_OS_WINDOW_FOCUS_IN) | (1u << SHADER_ANIM_EVENT_WINDOW_FOCUS_IN);
    const ShaderAnimEventMask out = (1u << SHADER_ANIM_EVENT_OS_WINDOW_FOCUS_OUT) | (1u << SHADER_ANIM_EVENT_WINDOW_FOCUS_OUT);
    osw->shader_anim_event_registry = (osw->shader_anim_event_registry & ~(focused ? out : in)) | (focused ? in : out);
}
bool custom_shader_needs_render(const ShaderAnimState *before, const ShaderAnimState *after, ShaderAnimEventMask event_mask, monotonic_t now);

// The modal popup in the active tab of the OS window, which gets all input to
// the OS window, zero if there is none, see Tab.modal_window_id
static inline id_type
modal_window_id(const OSWindow *osw) {
    if (!osw || !osw->num_tabs || osw->active_tab >= osw->num_tabs) return 0;
    const Tab *t = osw->tabs + osw->active_tab;
    if (!t->modal_window_id) return 0;
    for (unsigned i = 0; i < t->num_windows; i++) {
        if (t->windows[i].id == t->modal_window_id) return t->modal_window_id;
    }
    return 0;
}

static inline bool
can_show_key_hints(const OSWindow *w) {
    return w->is_focused && !modal_window_id(w);
}

// The window whose title is used for the OS window when tab is active, this is
// the active window, unless Python has set a different one, see Tab.title_window.
// NULL if there is none or that window is no longer in the tab, in which case
// the title is left unchanged until Python sets the new one, rather than using
// the active window, which could be a modal popup.
static inline Window *
title_window_for_tab(Tab *t) {
    if (!t->num_windows) return NULL;
    if (t->title_window_id) {
        for (unsigned i = 0; i < t->num_windows; i++) {
            if (t->windows[i].id == t->title_window_id) return t->windows + i;
        }
        return NULL;
    }
    return t->active_window < t->num_windows ? t->windows + t->active_window : NULL;
}

// The modal popup in the OS window that has the focus, zero if there is none,
// see modal_window_id()
static inline id_type
focused_os_window_modal_id(void) {
    for (size_t i = 0; i < global_state.num_os_windows; i++) {
        if (global_state.os_windows[i].is_focused) return modal_window_id(global_state.os_windows + i);
    }
    return 0;
}

void map_pointer_position(const OSWindow *os_window, double *x, double *y);
void set_os_window_mouse_position(OSWindow *window, double x, double y);
void swap_window_buffers(OSWindow *w);
void take_screenshot_of_rectangular_region(OSWindow *os_window, Region region, unsigned char *dst_buf, unsigned *thumb_w, unsigned *thumb_h, bool no_scaling);
void start_offscreen_rendering(OSWindow *os_window, Tab *tab, bool with_background_image);
void finish_offscreen_rendering(OSWindow *os_window, Tab *tab, Region region, unsigned char *dst_buf, unsigned *thumb_w, unsigned *thumb_h, bool no_scaling);
bool current_framebuffer_is_ok(void);
void request_drop_status_update(OSWindow *osw);
void register_mimes_for_drop(OSWindow *w, const char **mimes, size_t sz);
int request_drop_data(OSWindow *w, id_type wid, const char *mime);
void cancel_current_drag_source(void);
bool change_drag_image(int idx);
int start_window_drag(Window *w, bool in_test_mode);
int notify_drag_data_ready(id_type os_window_id, const char *mime_type, const char *data, size_t data_sz, int type);
BackgroundImage *background_image_for_os_window(OSWindow *w);
