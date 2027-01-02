/*
 * Copyright (C) 2017 Kovid Goyal <kovid at kovidgoyal.net>
 *
 * Distributed under terms of the GPL3 license.
 */

#pragma once
#include "data-types.h"
#include "monotonic.h"

// Bitmask values for GraphicsCommand.usage_hints
#define GRAPHICS_USAGE_HINT_TRANSIENT 1u

#define MAX_IMAGE_READ_TOKEN_SIZE 64u

typedef struct {
    unsigned char action, transmission_type, compressed, delete_action, report_supported;
    // Set for private commands, see grman_handle_private_command()
    unsigned char handle_verb;
    // The transmission medium the program used, when the daemon of a domain sends the data instead
    unsigned char original_medium;
    uint64_t image_handle;
    uint32_t format, more, id, image_number, data_sz, data_offset, placement_id, quiet, parent_id, parent_placement_id, usage_hints;
    uint32_t width, height, x_offset, y_offset;
    union {
        uint32_t cursor_movement, compose_mode;
    };
    union {
        uint32_t cell_x_offset, blend_mode;
    };
    union {
        uint32_t cell_y_offset, bgcolor;
    };
    union {
        uint32_t data_width, animation_state;
    };
    union {
        uint32_t data_height, loop_count;
    };
    union {
        uint32_t num_lines, frame_number;
    };
    union {
        uint32_t num_cells, other_frame_number;
    };
    union {
        int32_t z_index, gap;
    };
    size_t payload_sz;
    uint32_t unicode_placement, sampling_mode;
    int32_t offset_from_parent_x, offset_from_parent_y;
} GraphicsCommand;

typedef struct {
    float left, top, right, bottom;
} ImageRect;

// The values of the k key of the graphics protocol, how a placement is sampled when scaled
typedef enum {
    // Linear filtering, which blends pixels at the edges of the source rectangle with those outside it
    SAMPLING_LINEAR,
    // Linear filtering that uses only the pixels of the source rectangle
    SAMPLING_LINEAR_CLAMPED,
    // The nearest pixel of the source rectangle
    SAMPLING_NEAREST,
} SamplingMode;

typedef struct {
    ImageRect src_rect, dest_rect;
    // Unless sampling_mode is SAMPLING_LINEAR, the image is never sampled outside sample_rect
    ImageRect sample_rect;
    uint8_t sampling_mode;
    gpu_texture_t texture_id;
    uint32_t group_count;
    int z_index;
    // Zero for normal images, otherwise the number of bytes per pixel of an indexed color image
    uint8_t indexed_px_sz;
    // True for indexed color images drawn at their natural size or with nearest
    // neighbor sampling, which can use a shader that reads a single pixel. Always false for normal images.
    bool is_unscaled;
    // One plus the index of the smooth scroll region the image is drawn with,
    // clipped to its rectangle, zero if none. See ImageLayerRegion.
    uint8_t smooth_scroll_region;
    id_type image_id, ref_id;
} ImageRenderData;

#define MAX_IMAGE_LAYER_REGIONS 4u
// A smooth scroll region of the screen, images moving with it are drawn
// shifted by its offset and clipped to its rectangle
typedef struct ImageLayerRegion {
    uint32_t id;
    // The offset in rows, or in columns when horizontal
    float offset;
    bool horizontal;
    // The rectangle of the region [left, right) x [top, bottom), in cells
    int32_t left, top, right, bottom;
} ImageLayerRegion;

typedef struct {
    gpu_texture_t texture_id;
    unsigned int height, width;
    uint8_t *bitmap;
    uint32_t refcnt, id;
    size_t mmap_size;
} BackgroundImage;


#ifdef GRAPHICS_INTERNAL_APIS
typedef struct {
    float src_width, src_height, src_x, src_y;
    uint32_t cell_x_offset, cell_y_offset, num_cols, num_rows, effective_num_rows, effective_num_cols;
    int32_t z_index;
    int32_t start_row, start_column;
    // The number of columns the image was moved left by, to be in view after the
    // screen became narrower, see grman_keep_images_in_view()
    int32_t moved_left_by;
    // Set by grman_resize() for grman_keep_images_in_view()
    bool keep_in_view;
    // The size of a cell when the image was placed and the offsets in a cell of that size. When the cell
    // size changes the image is scaled so that it is in the same cells, see grman_rescale()
    struct {
        CellPixelSize cell;
        uint32_t x_offset, y_offset;
    } placed;
    // The size to draw the image at relative to its size in pixels, when neither num_cols nor num_rows is set
    float scale;
    uint32_t client_id;
    ImageRect src_rect;
    // The centers of the outermost pixels of the source rectangle the client asked for. Unlike src_rect, this does
    // not change when the placement is clipped, so that clipping does not change how the rest is drawn.
    ImageRect sample_rect;
    uint8_t sampling_mode;
    // Indicates whether this reference represents a cell ref that should be
    // removed when the corresponding cells are modified.
    // The internal id of the virtual ref this cell image was created from. Is a cell ref if this is non-zero.
    id_type virtual_ref_id;
    // Virtual refs are not displayed but they can be used as prototypes for
    // refs placed using unicode placeholders.
    bool is_virtual_ref;
    // The id of the smooth scroll region of the screen this image is moving
    // with, zero if none. Images moving with a region can be partially or
    // entirely outside its rectangle, in its overflow buffers.
    uint32_t smooth_scroll_region;

    struct {
        id_type img, ref;
        struct {
            int32_t x, y;
        } offset;
    } parent;

    id_type internal_id;
} ImageRef;

typedef struct {
    uint32_t gap, id, width, height, x, y, base_frame_id, bgcolor;
    bool is_opaque, is_4byte_aligned, alpha_blend, transient;
} Frame;

typedef enum { ANIMATION_STOPPED = 0, ANIMATION_LOADING = 1, ANIMATION_RUNNING = 2 } AnimationState;

typedef struct TextureRef {
    gpu_texture_t id;
    uint32_t refcnt;
} TextureRef;

#define NAME ref_map
#define KEY_TY id_type
#define VAL_TY ImageRef *
#include "kitty-verstable.h"

typedef struct {
    uint32_t client_id, client_number, width, height;
    TextureRef *texture;
    id_type internal_id;
    // Zero for normal images, otherwise the number of bytes per pixel of an
    // indexed color image. Such images cannot have more than one frame.
    uint8_t indexed_px_sz;

    bool root_frame_data_loaded;
    id_type ref_id_counter;
    Frame *extra_frames, root_frame;
    uint32_t current_frame_index, frame_id_counter, displayed_frame_id;
    uint64_t animation_duration;
    size_t extra_framecnt;
    monotonic_t atime;
    size_t used_storage;
    bool is_drawn;
    AnimationState animation_state;
    uint32_t max_loops, current_loop;
    monotonic_t current_frame_shown_at;
    ref_map refs_by_internal_id;
    // The disk cache that has the frames of an image copied from another
    // graphics manager, see grman_copy_images_for_pager(). NULL when they are
    // in the disk cache of the graphics manager of the image.
    PyObject *frames_cache;
    // The id with which the scrollback pager refers to an image the client
    // gave no id, see assign_pager_ids(), zero until it is given one
    uint32_t pager_id;
    // Identifies the data the image was last transmitted with, unique among
    // all graphics managers, which its copies keep, see grman_copy_images_for_pager()
    uint64_t data_id;
    // With which private commands refer to the image, zero for none
    uint64_t handle;
    // The unverified transmission medium the data of the image or of one of its frames was sent
    // with, zero if there is none or it was already reported, see grman_displayed_unverified_medium()
    unsigned char unverified_medium;
} Image;

// An image that was not loaded because of harden_graphics_protocol
typedef struct {
    uint32_t client_id, client_number;
    unsigned char medium;
} RefusedImage;

// Limits how often loading with the unverified transmission media, t=f, t=t and
// t=s, can fail, so that programs cannot use them to search for files. Both
// screens of a window share one, see charge_unverified_medium()
typedef struct {
    // The failures that count, one is forgotten every UNVERIFIED_FAILURE_INTERVAL
    unsigned used;
    monotonic_t refilled_at;
    // Set once there were too many, until the user resets the terminal
    bool blocked;
} UnverifiedMediaLimit;

typedef struct {
    id_type image_id;
    uint32_t frame_id;
} ImageAndFrame;

typedef struct {
    uint8_t *buf;
    size_t buf_capacity, buf_used;

    size_t data_sz;
    uint8_t *data;
    bool is_4byte_aligned;
    bool is_opaque, loading_completed_successfully;
    uint8_t indexed_px_sz;
    uint32_t width, height;
    GraphicsCommand start_command;
    ImageAndFrame loading_for;
    // The id of a query, to reply to it when its last chunk arrives
    uint32_t query_id;
} LoadData;

#define NAME image_map
#define KEY_TY id_type
#define VAL_TY Image *
#include "kitty-verstable.h"

#define NAME client_id_map
#define KEY_TY uint32_t
#define VAL_TY Image *
#include "kitty-verstable.h"

typedef struct {
    PyObject_HEAD

        size_t storage_limit;
    LoadData currently_loading;
    // That of private commands, so that they do not disturb the transmissions of programs
    LoadData private_loading;
    id_type image_id_counter;
    // The last id given to an image for the scrollback pager, see assign_pager_ids()
    uint64_t pager_id_counter;
    struct {
        size_t count, capacity;
        ImageRenderData *item;
    } render_data;
    bool layers_dirty;
    // The number of images below MIN_ZINDEX / 2, then the number of refs between MIN_ZINDEX / 2 and -1 inclusive, then the number of refs above 0 inclusive.
    size_t num_of_below_refs, num_of_negative_refs, num_of_positive_refs;
    // The number of visible refs to indexed color images
    size_t num_of_indexed_refs;
    unsigned int last_scrolled_by;
    float last_scroll_offset_lines;
    ImageLayerRegion last_layer_regions[MAX_IMAGE_LAYER_REGIONS];
    unsigned last_num_layer_regions;
    // The number of visible refs drawn clipped to a smooth scroll region
    size_t num_of_smooth_scroll_refs;
    size_t used_storage;
    PyObject *disk_cache;
    // Unique to each graphics manager, it is in the cache keys of the frames
    // of its images that are in the disk cache of another graphics manager
    uint32_t cache_namespace;
    // The token a=r commands must have to read the data of images, see
    // grman_set_read_token(). Reading is refused when read_token_sz is zero.
    uint8_t read_token[MAX_IMAGE_READ_TOKEN_SIZE];
    size_t read_token_sz;
    // The reply to the last a=r command, see handle_read_command()
    struct {
        char *buf;
        size_t sz;
    } read_reply;
    // For harden_graphics_protocol
    struct {
        // The unverified media the last command was refused because of and displayed an image of, zero if none
        unsigned char refused, displayed;
        // The last images that were refused, oldest first, to find out if the program tries to display them
        RefusedImage images[16];
        unsigned num_images;
        // The last command read only a part of a file, or asked for more than it has
        bool partial_read;
        // What limit points to unless the limit of another manager is used, which is then kept alive by limit_owner
        UnverifiedMediaLimit own_limit, *limit;
        PyObject *limit_owner;
    } unverified;
    bool has_images_needing_animation, context_made_current_for_this_command;
    id_type window_id;
    image_map images_by_internal_id;
    // Index of the images that have a client id, which no two of them share. Only add_image(), set_client_id(),
    // remove_image_itr() and free_all_images() change it and the set of images.
    client_id_map images_by_client_id;
} GraphicsManager;
#else
typedef struct {
    int x;
} *GraphicsManager;
#endif

typedef struct {
    int32_t amt, limit;
    index_type margin_top, margin_bottom;
    bool has_margins;
    // The history scrolls with the screen: lines move into it (amt < 0) or are popped back from it (amt > 0)
    bool scroll_history;
} ScrollData;

typedef struct SmoothScrollImageData {
    uint32_t region_id;
    // -1 when the rows (columns) of the region move up (left), 1 when they move down (right)
    int32_t amt;
    // Whether the columns rather than the rows of the region move
    bool horizontal;
    // The rectangle of the region [left, right) x [top, bottom)
    int32_t left, right, top, bottom;
    // Images that move entirely before (above or left of) before_limit or to
    // after_limit or after it are removed. When the scrollback is the overflow
    // buffer above the region, images above before_limit are in the
    // scrollback, they are only removed when they move above history_limit.
    int32_t before_limit, after_limit, history_limit;
    bool uses_history;
} SmoothScrollImageData;


static inline float
gl_size(const unsigned int sz, const unsigned int viewport_size) {
    // convert pixel sz to OpenGL coordinate system.
    const float px = 2.f / viewport_size;
    return px * sz;
}

static inline float
gl_pos_x(const int px_from_left_margin, const unsigned int viewport_size) {
    const float px = 2.f / viewport_size;
    return -1.f + px_from_left_margin * px;
}

static inline float
tex_pos_x(const int px_from_left_margin, const unsigned texture_width) {
    return px_from_left_margin / (float)texture_width;
}

static inline float
gl_pos_y(const int px_from_top_margin, const unsigned int viewport_size) {
    // NDC y increases downwards from -1 at the top, see gpu/api.h
    const float px = 2.f / viewport_size;
    return -1.f + px_from_top_margin * px;
}


typedef struct GraphicsRenderData {
    size_t count, capacity, num_of_below_refs, num_of_negative_refs, num_of_positive_refs, num_of_indexed_refs, num_of_smooth_scroll_refs;
    ImageRenderData *images;
} GraphicsRenderData;

GraphicsManager *grman_alloc(bool for_paused_rendering);
void grman_clear(GraphicsManager *, bool, CellPixelSize fg);
const char *grman_handle_command(GraphicsManager *self, const GraphicsCommand *g, const uint8_t *payload, Cursor *c, bool *is_dirty, CellPixelSize fg);
void grman_handle_private_command(GraphicsManager *self, const GraphicsCommand *g, const uint8_t *payload, bool *is_dirty);
bool grman_has_handle(const GraphicsManager *self, uint64_t handle);
unsigned char grman_displayed_unverified_medium(const GraphicsManager *self);
void grman_share_unverified_media_limit(GraphicsManager *self, GraphicsManager *other);
bool grman_unverified_media_blocked(const GraphicsManager *self);
void grman_block_unverified_media(GraphicsManager *self, bool blocked);
void grman_put_cell_image(
    GraphicsManager *self,
    uint32_t row,
    uint32_t col,
    uint32_t image_id,
    uint32_t placement_id,
    uint32_t x,
    uint32_t y,
    uint32_t w,
    uint32_t h,
    uint32_t smooth_scroll_region,
    CellPixelSize cell);
bool grman_update_layers(
    GraphicsManager *self,
    unsigned int scrolled_by,
    float scroll_offset_lines,
    float screen_left,
    float screen_top,
    float dx,
    float dy,
    unsigned int num_cols,
    unsigned int num_rows,
    CellPixelSize,
    const ImageLayerRegion *regions,
    unsigned num_regions);
void grman_scroll_images(GraphicsManager *self, const ScrollData *, CellPixelSize fg);
void grman_smooth_scroll_images(GraphicsManager *self, const SmoothScrollImageData *data, CellPixelSize cell);
void grman_smooth_scroll_release_images(
    GraphicsManager *self, uint32_t region_id, int32_t left, int32_t top, int32_t right, int32_t bottom, bool horizontal, bool clip_before, CellPixelSize cell);
bool grman_has_any_images(GraphicsManager *self);
struct TrackedPositions;
bool grman_positions_for_resize(const GraphicsManager *self, struct TrackedPositions *ans);
void grman_resize(GraphicsManager *, const struct TrackedPositions *positions, index_type old_columns, index_type num_history_lines, CellPixelSize cell);
// Whether num_rows rows of the screen, starting at first_row, which is negative for the history, have no text
typedef bool (*rows_are_blank_func)(void *data, int32_t first_row, uint32_t num_rows);
void grman_keep_images_in_view(GraphicsManager *, index_type columns, rows_are_blank_func, void *data);
void grman_rescale(GraphicsManager *self, CellPixelSize fg);
// The rows of a vertically scrolling smooth scroll region. The cell images
// moving with it that are outside these rows are in its overflow buffers.
typedef struct CellImageRegionRows {
    uint32_t id;
    int32_t top, bottom;
} CellImageRegionRows;
void grman_remove_cell_images(GraphicsManager *self, int32_t top, int32_t bottom, const CellImageRegionRows *kept, unsigned num_kept);
void grman_remove_region_cell_images(GraphicsManager *self, int32_t row, uint32_t region_id);
void grman_remove_cell_images_in_rows(GraphicsManager *self, int32_t first_row, uint32_t num_rows, const uint8_t *rows);
void grman_remove_all_cell_images(GraphicsManager *self);
void gpu_data_for_image(ImageRenderData *ans, float left, float top, float right, float bottom);
bool png_from_file_pointer(FILE *fp, const char *path, uint8_t **data, unsigned int *width, unsigned int *height, size_t *sz);
bool png_path_to_bitmap(const char *path, uint8_t **data, unsigned int *width, unsigned int *height, size_t *sz);
bool
png_from_data(void *png_data, size_t png_data_sz, const char *path_for_error_messages, uint8_t **data, unsigned int *width, unsigned int *height, size_t *sz);
bool image_path_to_bitmap(const char *path, uint8_t **data, unsigned int *width, unsigned int *height, size_t *sz);
bool scan_active_animations(GraphicsManager *self, const monotonic_t now, monotonic_t *minimum_gap, bool os_window_context_set);
void grman_pause_rendering(GraphicsManager *self, GraphicsManager *dest);
bool grman_add_rgba_image(GraphicsManager *self, GraphicsManager *owner, uint32_t client_id, uint32_t width, uint32_t height, const uint8_t *rgba);
void grman_copy_images_for_pager(GraphicsManager *self, GraphicsManager *dest, bool only_placed, bool only_new);
void grman_set_read_token(GraphicsManager *self, const uint8_t *token, size_t sz);
const char *grman_read_reply(const GraphicsManager *self, size_t *sz);
const char *grman_finish_read_reply(GraphicsManager *self, const GraphicsCommand *g, bool written);
size_t grman_pager_placements(
    GraphicsManager *self, bool virtual_placements, int32_t first_row, int32_t limit_row, index_type columns, CellPixelSize cell, PagerPlacement **ans);
PyObject *grman_render_data_as_python(GraphicsManager *self);
void grman_mark_layers_dirty(GraphicsManager *self);
void grman_set_window_id(GraphicsManager *self, id_type id);
bool grman_has_images(GraphicsManager *self);
GraphicsRenderData grman_render_data(GraphicsManager *self);
