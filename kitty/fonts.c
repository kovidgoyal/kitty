/*
 * vim:fileencoding=utf-8
 * fonts.c
 * Copyright (C) 2017 Kovid Goyal <kovid at kovidgoyal.net>
 *
 * Distributed under terms of the GPL3 license.
 */

#include "fonts.h"
#include "pyport.h"
#include "charsets.h"
#include "state.h"
#include "char-props.h"
#include "decorations.h"
#include "glyph-cache.h"
#include "shaped-run-cache.h"
#include "print-graphics.h"
#include "simd-string.h"
#include "vector-glyph.h"

#define MISSING_GLYPH 1
#define MAX_NUM_EXTRA_GLYPHS_PUA 4u

#define debug debug_fonts

static PyObject *python_send_to_gpu_impl = NULL;
extern PyTypeObject Line_Type;

enum { GLYPH_FONT = -4, NO_FONT = -3, MISSING_FONT = -2, BLANK_FONT = -1, BOX_FONT = 0 };
// The maximum number of sprite slots used for glyphs registered with the glyph
// protocol in a font group, the number one window can use, and the maximum
// number of sprites (one per cell) for each glyph, which can be rendered with
// different parameters. Sprites are freed when their glyph is, these bound the
// GPU memory programs can make kitty use.
static size_t MAX_GLYPH_PROTOCOL_SPRITES = 65536u, MAX_GLYPH_PROTOCOL_SPRITES_PER_WINDOW = 16384u, MAX_GLYPH_PROTOCOL_ENTRIES_PER_GLYPH = 1024u;
typedef enum { LIGATURE_UNKNOWN, INFINITE_LIGATURE_START, INFINITE_LIGATURE_MIDDLE, INFINITE_LIGATURE_END } LigatureType;


typedef struct {
    unsigned x, y, z, xnum, ynum, max_y;
} GPUSpriteTracker;

typedef struct RunFont {
    unsigned scale, subscale_n, subscale_d, multicell_y;
    union {
        struct {
            uint8_t vertical : 4;
            uint8_t horizontal : 4;
        };
        uint8_t val;
    } align;
    ssize_t font_idx;
} RunFont;

// Tags the sprite key of an RTL multi-cell group, whose canvas differs from the LTR one. The key has no spare byte, so
// the tag is ORed into the alignment byte, whose halign values only use the low bits
#define SPRITE_KEY_RTL 0x80
static_assert(HALIGN_BITS < 4, "SPRITE_KEY_RTL overlaps halign values");

static hb_buffer_t *harfbuzz_buffer = NULL;
static hb_feature_t hb_features[3] = {{0}};
static struct {
    char_type *codepoints;
    size_t capacity, num_codepoints;
    // Maps HarfBuzz clusters to cells: for every codepoint offset i in
    // [0, num_codepoints], ending_by is the number of cells all of whose
    // codepoints are before i and starting_before the number of cells whose
    // first codepoint is before i, both counting multicell cells by width
    struct {
        uint32_t ending_by, starting_before;
    } *cells_at;
    size_t cells_at_capacity;
} shape_buffer = {0};
static size_t max_texture_size = 1024, max_array_len = 1024;
typedef enum { LIGA_FEATURE, DLIG_FEATURE, CALT_FEATURE } HBFeature;

typedef struct {
    char_type left, right;
    size_t font_idx;
} SymbolMap;

static SymbolMap *symbol_maps = NULL, *narrow_symbols = NULL;
static size_t num_symbol_maps = 0, num_narrow_symbols = 0;

typedef enum { SPACER_STRATEGY_UNKNOWN, SPACERS_BEFORE, SPACERS_AFTER, SPACERS_IOSEVKA } SpacerStrategy;

typedef struct {
    PyObject *face;
    // Map glyphs to sprite map co-ords
    SPRITE_POSITION_MAP_HANDLE sprite_position_hash_table;
    hb_feature_t *ffs_hb_features;
    size_t num_ffs_hb_features;
    GLYPH_PROPERTIES_MAP_HANDLE glyph_properties_hash_table;
    SHAPED_RUN_MAP_HANDLE shaped_run_hash_table;
    bool bold, italic, emoji_presentation;
    SpacerStrategy spacer_strategy;
} Font;

typedef struct Canvas {
    pixel *buf;
    uint8_t *alpha_mask;
    size_t size_in_bytes, alpha_mask_sz_in_bytes;
} Canvas;

#define NAME fallback_font_map_t
#define KEY_TY const char *
#define VAL_TY size_t
static void
free_const(const void *x) {
    free((void *)x);
}
#define KEY_DTOR_FN free_const
#include "kitty-verstable.h"

typedef struct ScaledFontData {
    FontCellMetrics fcm;
    double font_sz_in_pts;
} ScaledFontData;

#define NAME scaled_font_map_t
#define KEY_TY float
#define VAL_TY ScaledFontData
#define HASH_FN vt_hash_float
#define CMPR_FN vt_cmpr_float
#include "kitty-verstable.h"

typedef union DecorationsKey {
    struct {
        uint8_t scale : 8, subscale_n : 8, subscale_d : 8, align : 8, multicell_y : 8, u1 : 8, u2 : 8, u3 : 8;
    };
    uint64_t val;
} DecorationsKey;
static_assert(sizeof(DecorationsKey) == sizeof(uint64_t), "Fix the ordering of DecorationsKey");

typedef struct DecorationMetadata {
    sprite_index start_idx;
    DecorationGeometry underline_region;
} DecorationMetadata;

static uint64_t
hash_decorations_key(DecorationsKey k) {
    return vt_hash_integer(k.val);
}
static bool
cmpr_decorations_key(DecorationsKey a, DecorationsKey b) {
    return a.val == b.val;
}
// Sprites of glyphs registered with the glyph protocol. A glyph can be rendered
// with different parameters, each of which has its own sprites. A sprite is
// identified by the content hash of the glyph and the parameters.
typedef struct GlyphSpriteKey {
    uint64_t hash;
    uint8_t col, num_cols, scale, subscale, multicell_y, align, unused1, unused2;
} GlyphSpriteKey;
static_assert(sizeof(GlyphSpriteKey) == 16, "Fix the ordering of GlyphSpriteKey");

typedef struct GlyphSpriteValue {
    SpritePosition sp;
    // The id of the glyph registry of the window charged for the sprite slots
    uint64_t owner;
    // The number of slots in the sprite map used, zero for sprites that are
    // MISSING_GLYPH because the glyph is too complex to render
    uint8_t num_slots;
} GlyphSpriteValue;

static uint64_t
hash_glyph_sprite_key(GlyphSpriteKey k) {
    uint64_t params;
    memcpy(&params, (const uint8_t *)&k + sizeof(k.hash), sizeof(params));
    return vt_hash_integer(k.hash ^ (params * 0x9E3779B97F4A7C15ull));
}

static bool
cmpr_glyph_sprite_key(GlyphSpriteKey a, GlyphSpriteKey b) {
    return memcmp(&a, &b, sizeof(a)) == 0;
}

#define NAME glyph_sprite_map
#define KEY_TY GlyphSpriteKey
#define VAL_TY GlyphSpriteValue
#define HASH_FN hash_glyph_sprite_key
#define CMPR_FN cmpr_glyph_sprite_key
#include "kitty-verstable.h"

// The keys of the sprites of a glyph, so that they can be freed with the glyph
typedef struct GlyphSprites {
    size_t count, capacity;
    GlyphSpriteKey *keys;
} GlyphSprites;

#define NAME glyph_sprites_map
#define KEY_TY uint64_t
#define VAL_TY GlyphSprites *
#define HASH_FN vt_hash_integer
#define CMPR_FN vt_cmpr_integer
#include "kitty-verstable.h"

// Sprite slots that were freed, for reuse
typedef struct SpriteHoles {
    sprite_index *items;
    size_t count, capacity;
} SpriteHoles;

#define NAME decorations_index_map_t
#define KEY_TY DecorationsKey
#define VAL_TY DecorationMetadata
#define HASH_FN hash_decorations_key
#define CMPR_FN cmpr_decorations_key
#include "kitty-verstable.h"


typedef struct {
    FONTS_DATA_HEAD
    id_type id;
    size_t fonts_capacity, fonts_count, fallback_fonts_count;
    ssize_t medium_font_idx, bold_font_idx, italic_font_idx, bi_font_idx, first_symbol_font_idx, first_fallback_font_idx;
    Font *fonts;
    Canvas canvas;
    GPUSpriteTracker sprite_tracker;
    fallback_font_map_t fallback_font_map;
    scaled_font_map_t scaled_font_map;
    decorations_index_map_t decorations_index_map;
    // Sprites for glyphs registered with the glyph protocol, keyed by the
    // content hash of the glyph. The sprites of a glyph are freed when the
    // glyph is, as no cell can use it then, and the freed slots are reused.
    glyph_sprites_map glyph_sprites;
    glyph_sprite_map glyph_sprite_positions;
    // Freed single slots and pairs of adjacent slots in the same row of the sprite map
    SpriteHoles single_holes, pair_holes;
    // The number of slots in use by glyph sprites
    size_t glyph_protocol_sprite_count;
} FontGroup;

static FontGroup *font_groups = NULL;
static size_t font_groups_capacity = 0;
static size_t num_font_groups = 0;
static id_type font_group_id_counter = 0;
static void initialize_font_group(FontGroup *fg);

static void
display_glyph(const pixel *b, unsigned width, unsigned height) {
    print_abgr32(b, width, height);
}

static void
dump_sprite(pixel *b, unsigned width, unsigned height) {
    for (unsigned y = 0; y < height; y++) {
        pixel *p = b + y * width;
        for (unsigned x = 0; x < width; x++) printf("%d ", p[x] != 0);
        printf("\n");
    }
}

static void
python_send_to_gpu(FontGroup *fg, sprite_index idx, pixel *buf) {
    if (0) dump_sprite(buf, fg->fcm.cell_width, fg->fcm.cell_height);
    unsigned int x, y, z;
    sprite_index_to_pos(idx, fg->sprite_tracker.xnum, fg->sprite_tracker.ynum, &x, &y, &z);
    const size_t sprite_size = (size_t)fg->fcm.cell_width * fg->fcm.cell_height;
    PyObject *ret = PyObject_CallFunction(python_send_to_gpu_impl, "IIIy#", x, y, z, buf, sprite_size * sizeof(buf[0]));
    if (ret == NULL) PyErr_Print();
    else Py_DECREF(ret);
}

static size_t
canvas_size_for(const FontGroup *fg, unsigned cells, unsigned scale) {
    return sizeof(fg->canvas.buf[0]) * 3u * cells * fg->fcm.cell_width * (fg->fcm.cell_height + 1) * scale * scale;
}

// Grow the canvas to hold at least cells at scale and min_size_in_bytes, without clearing it
static void
reserve_canvas(FontGroup *fg, unsigned cells, unsigned scale, size_t min_size_in_bytes) {
    const size_t estimate = canvas_size_for(fg, cells, scale);
    if (MAX(estimate, min_size_in_bytes) > fg->canvas.size_in_bytes) {
        free(fg->canvas.buf);
        // Leave room for larger groups, so that the canvas is not reallocated for each of them. A minimum size larger
        // than the estimate is an exact requirement, so it gets less room than the generous estimate.
        if (min_size_in_bytes > estimate) fg->canvas.size_in_bytes = min_size_in_bytes + min_size_in_bytes / 2;
        else fg->canvas.size_in_bytes = canvas_size_for(fg, MAX(8u, cells + 4u), MAX(scale, 4u));
        fg->canvas.buf = malloc(fg->canvas.size_in_bytes);
        if (!fg->canvas.buf) fatal("Out of memory allocating canvas");
    }
    const size_t mask_size_in_bytes =
        sizeof(fg->canvas.alpha_mask[0]) * SUPERSAMPLE_FACTOR * SUPERSAMPLE_FACTOR * 2 * fg->fcm.cell_width * fg->fcm.cell_height * scale * scale;
    if (mask_size_in_bytes > fg->canvas.alpha_mask_sz_in_bytes) {
        free(fg->canvas.alpha_mask);
        fg->canvas.alpha_mask_sz_in_bytes = mask_size_in_bytes;
        fg->canvas.alpha_mask = malloc(fg->canvas.alpha_mask_sz_in_bytes);
        if (!fg->canvas.alpha_mask) fatal("Out of memory allocating canvas");
    }
}

static void
ensure_canvas_can_fit(FontGroup *fg, unsigned cells, unsigned scale) {
    reserve_canvas(fg, cells, scale, 0);
    if (fg->canvas.buf) memset(fg->canvas.buf, 0, canvas_size_for(fg, cells, scale));
}

static void
save_window_font_groups(void) {
    for (size_t o = 0; o < global_state.num_os_windows; o++) {
        OSWindow *w = global_state.os_windows + o;
        w->temp_font_group_id = w->fonts_data ? ((FontGroup *)(w->fonts_data))->id : 0;
    }
}

static void
restore_window_font_groups(void) {
    for (size_t o = 0; o < global_state.num_os_windows; o++) {
        OSWindow *w = global_state.os_windows + o;
        w->fonts_data = NULL;
        for (size_t i = 0; i < num_font_groups; i++) {
            if (font_groups[i].id == w->temp_font_group_id) {
                w->fonts_data = (FONTS_DATA_HANDLE)(font_groups + i);
                break;
            }
        }
    }
}

static bool
font_group_is_unused(FontGroup *fg) {
    for (size_t o = 0; o < global_state.num_os_windows; o++) {
        OSWindow *w = global_state.os_windows + o;
        if (w->temp_font_group_id == fg->id) return false;
    }
    return true;
}

void
free_maps(Font *font) {
    free_sprite_position_hash_table(&font->sprite_position_hash_table);
    free_glyph_properties_hash_table(&font->glyph_properties_hash_table);
    free_shaped_run_hash_table(&font->shaped_run_hash_table);
}

static void
del_font(Font *f) {
    Py_CLEAR(f->face);
    free(f->ffs_hb_features);
    f->ffs_hb_features = NULL;
    free_maps(f);
    f->bold = false;
    f->italic = false;
}

static void
del_font_group(FontGroup *fg) {
    free(fg->canvas.buf);
    free(fg->canvas.alpha_mask);
    fg->canvas = (Canvas){0};
    free_sprite_data((FONTS_DATA_HANDLE)fg);
    vt_cleanup(&fg->fallback_font_map);
    vt_cleanup(&fg->scaled_font_map);
    vt_cleanup(&fg->decorations_index_map);
    for (glyph_sprites_map_itr i = vt_first(&fg->glyph_sprites); !vt_is_end(i); i = vt_next(i)) {
        free(i.data->val->keys);
        free(i.data->val);
    }
    vt_cleanup(&fg->glyph_sprites);
    vt_cleanup(&fg->glyph_sprite_positions);
    free(fg->single_holes.items);
    free(fg->pair_holes.items);
    zero_at_ptr(&fg->single_holes);
    zero_at_ptr(&fg->pair_holes);
    fg->glyph_protocol_sprite_count = 0;
    for (size_t i = 0; i < fg->fonts_count; i++) del_font(fg->fonts + i);
    free(fg->fonts);
    fg->fonts = NULL;
    fg->fonts_count = 0;
}

static void
trim_unused_font_groups(void) {
    save_window_font_groups();
    size_t i = 0;
    while (i < num_font_groups) {
        if (font_group_is_unused(font_groups + i)) {
            del_font_group(font_groups + i);
            size_t num_to_right = (--num_font_groups) - i;
            if (!num_to_right) break;
            memmove(font_groups + i, font_groups + 1 + i, num_to_right * sizeof(FontGroup));
        } else i++;
    }
    restore_window_font_groups();
}

static void
add_font_group(void) {
    if (num_font_groups) trim_unused_font_groups();
    if (num_font_groups >= font_groups_capacity) {
        save_window_font_groups();
        font_groups_capacity += 5;
        font_groups = realloc(font_groups, sizeof(FontGroup) * font_groups_capacity);
        if (font_groups == NULL) fatal("Out of memory creating a new font group");
        restore_window_font_groups();
    }
    num_font_groups++;
}

static FontGroup *
font_group_for(double font_sz_in_pts, double logical_dpi_x, double logical_dpi_y) {
    for (size_t i = 0; i < num_font_groups; i++) {
        FontGroup *fg = font_groups + i;
        if (fg->font_sz_in_pts == font_sz_in_pts && fg->logical_dpi_x == logical_dpi_x && fg->logical_dpi_y == logical_dpi_y) return fg;
    }
    add_font_group();
    FontGroup *fg = font_groups + num_font_groups - 1;
    zero_at_ptr(fg);
    fg->font_sz_in_pts = font_sz_in_pts;
    fg->logical_dpi_x = logical_dpi_x;
    fg->logical_dpi_y = logical_dpi_y;
    fg->id = ++font_group_id_counter;
    initialize_font_group(fg);
    return fg;
}


// Sprites {{{

static void sprite_tracker_set_layout(GPUSpriteTracker *sprite_tracker, unsigned int cell_width, unsigned int cell_height);

void
sprite_tracker_set_limits(size_t max_texture_size_, size_t max_array_len_) {
    max_texture_size = max_texture_size_;
    max_array_len = MIN(0xfffu, max_array_len_);
    // Font groups are created before there is an OpenGL context, so they size
    // their sprite layout using the conservative defaults above. Redo the
    // layout now that the real limits are known. Only safe while no sprite has
    // been allocated yet, since changing xnum/ynum changes what texture
    // position an already handed out sprite index maps to.
    for (size_t i = 0; i < num_font_groups; i++) {
        FontGroup *fg = font_groups + i;
        GPUSpriteTracker *st = &fg->sprite_tracker;
        if (!st->x && !st->y && !st->z && st->ynum <= 1 && fg->fcm.cell_width && fg->fcm.cell_height)
            sprite_tracker_set_layout(st, fg->fcm.cell_width, fg->fcm.cell_height);
    }
}

static bool
do_increment(FontGroup *fg) {
    fg->sprite_tracker.x++;
    if (fg->sprite_tracker.x >= fg->sprite_tracker.xnum) {
        fg->sprite_tracker.x = 0;
        fg->sprite_tracker.y++;
        if (fg->sprite_tracker.y + 1 > fg->sprite_tracker.ynum) {
            // texture reallocation copies all sprites
            fg->sprite_tracker.ynum = MIN(fg->sprite_tracker.max_y, MAX(fg->sprite_tracker.y + 1, fg->sprite_tracker.ynum * 2));
        }
        if (fg->sprite_tracker.y >= fg->sprite_tracker.max_y) {
            fg->sprite_tracker.y = 0;
            fg->sprite_tracker.z++;
            if (fg->sprite_tracker.z >= MIN((size_t)UINT16_MAX, max_array_len)) {
                PyErr_SetString(PyExc_RuntimeError, "Out of texture space for sprites");
                return false;
            }
        }
    }
    return true;
}

static uint32_t
current_sprite_index(const GPUSpriteTracker *sprite_tracker) {
    return sprite_tracker->z * (sprite_tracker->xnum * sprite_tracker->ynum) + sprite_tracker->y * sprite_tracker->xnum + sprite_tracker->x;
}

static SpritePosition *
sprite_position_for(FontGroup *fg, RunFont rf, glyph_index *glyphs, unsigned glyph_count, uint8_t ligature_index, unsigned cell_count, bool rtl_group) {
    bool created;
    Font *font = fg->fonts + rf.font_idx;
    uint8_t subscale = ((rf.subscale_n & 0xf) << 4) | (rf.subscale_d & 0xf);
    SpritePosition *s = find_or_create_sprite_position(
        font->sprite_position_hash_table,
        glyphs,
        glyph_count,
        ligature_index,
        cell_count,
        rf.scale,
        subscale,
        rf.multicell_y,
        rf.align.val | (rtl_group ? SPRITE_KEY_RTL : 0),
        &created);
    if (!s) {
        PyErr_NoMemory();
        return NULL;
    }
    return s;
}

void
sprite_tracker_current_layout(FONTS_DATA_HANDLE data, unsigned int *x, unsigned int *y, unsigned int *z) {
    FontGroup *fg = (FontGroup *)data;
    *x = fg->sprite_tracker.xnum;
    *y = fg->sprite_tracker.ynum;
    *z = fg->sprite_tracker.z;
}


static void
sprite_tracker_set_layout(GPUSpriteTracker *sprite_tracker, unsigned int cell_width, unsigned int cell_height) {
    sprite_tracker->xnum = MIN(MAX(1u, max_texture_size / cell_width), (size_t)UINT16_MAX);
    sprite_tracker->max_y = MIN(MAX(1u, max_texture_size / (cell_height + 1)), (size_t)UINT16_MAX);
    sprite_tracker->ynum = 1;
    sprite_tracker->x = 0;
    sprite_tracker->y = 0;
    sprite_tracker->z = 0;
}

static void
calculate_underline_exclusion_zones(pixel *buf, const FontGroup *fg, DecorationGeometry dg, FontCellMetrics scaled_metrics) {
    pixel *ans = buf + fg->fcm.cell_height * fg->fcm.cell_width;
    const unsigned bottom = MIN(dg.top + dg.height, fg->fcm.cell_height);
    unsigned thickness = scaled_metrics.underline_thickness;
    switch (OPT(underline_exclusion.unit)) {
        case 2: thickness = ((long)round((OPT(underline_exclusion).thickness * (fg->logical_dpi_x / 72.0)))); break;
        case 1: thickness = (unsigned)OPT(underline_exclusion).thickness; break;
        default: thickness = (unsigned)(OPT(underline_exclusion).thickness * thickness); break;
    }
    thickness = MAX(1u, thickness);
    if (0) printf("dg: %u %u cell_height: %u scaled_cell_height: %u\n", dg.top, dg.height, fg->fcm.cell_height, scaled_metrics.cell_height);
    if (0) {
        display_glyph(buf, fg->fcm.cell_width, fg->fcm.cell_height);
        printf("\n");
    }
    unsigned max_overlap = 0;
#define is_rendered(x, y) ((buf[(y) * fg->fcm.cell_width + (x)] & 0x000000ff) > 0)
    for (unsigned x = 0; x < fg->fcm.cell_width; x++) {
        for (unsigned y = dg.top; y < bottom && !ans[x]; y++) {
            if (is_rendered(x, y)) {
                while (y + 1 < bottom && is_rendered(x, y + 1)) y++;
                max_overlap = MAX(max_overlap, y - dg.top + 1);
                unsigned start_x = x > thickness ? x - thickness : 0;
                for (unsigned dx = start_x; dx < MIN(x + thickness, fg->fcm.cell_width); dx++) ans[dx] = 0xffffffff;
                break;
            }
        }
    }
#undef is_rendered
    if (dg.height > 1 && max_overlap <= dg.height / 2) {
        // ignore half thickness overlap as this is likely a false positive not an actual descender
        memset(ans, 0, fg->fcm.cell_width * sizeof(ans[0]));
    }
    if (0) dump_sprite(ans, fg->fcm.cell_width, 1);
}

static sprite_index
upload_sprite(FontGroup *fg, sprite_index ans, pixel *buf, DecorationMetadata dec, FontCellMetrics scaled_metrics) {
    if (python_send_to_gpu_impl) {
        python_send_to_gpu(fg, ans, buf);
        return ans;
    }
    if (dec.underline_region.height && OPT(underline_exclusion).thickness > 0)
        calculate_underline_exclusion_zones(buf, fg, dec.underline_region, scaled_metrics);
    send_sprite_to_gpu((FONTS_DATA_HANDLE)fg, ans, buf, dec.start_idx);
    if (0) {
        printf("Sprite: %u dec_idx: %u\n", ans, dec.start_idx);
        display_glyph(buf, fg->fcm.cell_width, fg->fcm.cell_height);
        printf("\n");
    }
    return ans;
}

static sprite_index
current_send_sprite_to_gpu(FontGroup *fg, pixel *buf, DecorationMetadata dec, FontCellMetrics scaled_metrics) {
    sprite_index ans = current_sprite_index(&fg->sprite_tracker);
    if (!do_increment(fg)) return 0;
    return upload_sprite(fg, ans, buf, dec, scaled_metrics);
}


// }}}

static PyObject *
desc_to_face(PyObject *desc, FONTS_DATA_HANDLE fg) {
    PyObject *d = specialize_font_descriptor(desc, fg->font_sz_in_pts, fg->logical_dpi_x, fg->logical_dpi_y);
    if (d == NULL) return NULL;
    PyObject *ans = face_from_descriptor(d, fg);
    Py_DECREF(d);
    return ans;
}

static void
add_feature(FontFeatures *output, const hb_feature_t *feature) {
    for (size_t i = 0; i < output->count; i++) {
        if (output->features[i].tag == feature->tag) {
            output->features[i] = *feature;
            return;
        }
    }
    output->features[output->count++] = *feature;
}

static const char *
tag_to_string(uint32_t tag, uint8_t bytes[5]) {
    bytes[0] = (tag >> 24) & 0xff;
    bytes[1] = (tag >> 16) & 0xff;
    bytes[2] = (tag >> 8) & 0xff;
    bytes[3] = (tag) & 0xff;
    bytes[4] = 0;
    return (const char *)bytes;
}

PyObject *
font_features_as_dict(const FontFeatures *font_features) {
    RAII_PyObject(ans, PyDict_New());
    if (!ans) return NULL;
    char buf[256];
    char tag[5] = {0};
    for (size_t i = 0; i < font_features->count; i++) {
        tag_to_string(font_features->features[i].tag, (unsigned char *)tag);
        hb_feature_to_string(&font_features->features[i], buf, arraysz(buf));
        PyObject *t = PyUnicode_FromString(buf);
        if (!t) return NULL;
        if (PyDict_SetItemString(ans, tag, t) != 0) return NULL;
    }
    Py_INCREF(ans);
    return ans;
}

bool
create_features_for_face(const char *psname, PyObject *features, FontFeatures *output) {
    size_t count_from_descriptor = features ? PyTuple_GET_SIZE(features) : 0;
    __typeof__(OPT(font_features).entries) from_opts = NULL;
    if (psname) {
        for (size_t i = 0; i < OPT(font_features).num && !from_opts; i++) {
            __typeof__(OPT(font_features).entries) e = OPT(font_features).entries + i;
            if (strcmp(e->psname, psname) == 0) from_opts = e;
        }
    }
    size_t count_from_opts = from_opts ? from_opts->num : 0;
    output->features = calloc(MAX(2u, count_from_opts + count_from_descriptor), sizeof(output->features[0]));
    if (!output->features) {
        PyErr_NoMemory();
        return false;
    }
    for (size_t i = 0; i < count_from_opts; i++) { add_feature(output, &from_opts->features[i]); }
    for (size_t i = 0; i < count_from_descriptor; i++) {
        ParsedFontFeature *f = (ParsedFontFeature *)PyTuple_GET_ITEM(features, i);
        add_feature(output, &f->feature);
    }
    if (!output->count) {
        if (strstr(psname, "NimbusMonoPS-") == psname) {
            add_feature(output, &hb_features[LIGA_FEATURE]);
            add_feature(output, &hb_features[DLIG_FEATURE]);
        }
    }
    return true;
}

static bool
init_hash_tables(Font *f) {
    f->sprite_position_hash_table = create_sprite_position_hash_table();
    if (!f->sprite_position_hash_table) {
        PyErr_NoMemory();
        return false;
    }
    f->glyph_properties_hash_table = create_glyph_properties_hash_table();
    if (!f->glyph_properties_hash_table) {
        PyErr_NoMemory();
        return false;
    }
    f->shaped_run_hash_table = create_shaped_run_hash_table();
    if (!f->shaped_run_hash_table) {
        PyErr_NoMemory();
        return false;
    }
    return true;
}

static bool
init_font(Font *f, PyObject *face, bool bold, bool italic, bool emoji_presentation) {
    f->face = face;
    Py_INCREF(f->face);
    f->bold = bold;
    f->italic = italic;
    f->emoji_presentation = emoji_presentation;
    if (!init_hash_tables(f)) return false;
    const FontFeatures *features = features_for_face(face);
    f->ffs_hb_features = calloc(1 + features->count, sizeof(hb_feature_t));
    if (!f->ffs_hb_features) {
        PyErr_NoMemory();
        return false;
    }
    f->num_ffs_hb_features = features->count;
    if (features->count) memcpy(f->ffs_hb_features, features->features, sizeof(hb_feature_t) * features->count);
    memcpy(f->ffs_hb_features + f->num_ffs_hb_features++, &hb_features[CALT_FEATURE], sizeof(hb_feature_t));
    return true;
}

static void
free_font_groups(void) {
    if (font_groups) {
        // Clear dangling pointers into font_groups, otherwise the next call to
        // save_window_font_groups() would read freed memory
        for (size_t o = 0; o < global_state.num_os_windows; o++) global_state.os_windows[o].fonts_data = NULL;
        for (size_t i = 0; i < num_font_groups; i++) del_font_group(font_groups + i);
        free(font_groups);
        font_groups = NULL;
        font_groups_capacity = 0;
        num_font_groups = 0;
    }
}

static void
adjust_metric(unsigned int *metric, float adj, AdjustmentUnit unit, double dpi) {
    if (adj == 0.f) return;
    int a = 0;
    switch (unit) {
        case POINT: a = ((long)round((adj * (dpi / 72.0)))); break;
        case PERCENT: *metric = (int)roundf((fabsf(adj) * (float)*metric) / 100.f); return;
        case PIXEL: a = (int)roundf(adj); break;
    }
    *metric = (a < 0 && -a > (int)*metric) ? 0 : *metric + a;
}

static unsigned int
adjust_ypos(unsigned int pos, unsigned int cell_height, int adjustment) {
    if (adjustment >= 0) adjustment = MIN(adjustment, (int)pos - 1);
    else adjustment = MAX(adjustment, (int)pos - (int)cell_height + 1);
    return pos - adjustment;
}

static void
calc_cell_metrics(FontGroup *fg, PyObject *face) {
    fg->fcm = cell_metrics(face);
    if (!fg->fcm.cell_width) fatal("Failed to calculate cell width for the specified font");
    unsigned int before_cell_height = fg->fcm.cell_height;
    unsigned int cw = fg->fcm.cell_width, ch = fg->fcm.cell_height;
    adjust_metric(&cw, OPT(cell_width).val, OPT(cell_width).unit, fg->logical_dpi_x);
    adjust_metric(&ch, OPT(cell_height).val, OPT(cell_height).unit, fg->logical_dpi_y);
#define MAX_DIM 1000
#define MIN_WIDTH 2
#define MIN_HEIGHT 4
    if (cw >= MIN_WIDTH && cw <= MAX_DIM) fg->fcm.cell_width = cw;
    else log_error("Cell width invalid after adjustment, ignoring modify_font cell_width");
    if (ch >= MIN_HEIGHT && ch <= MAX_DIM) fg->fcm.cell_height = ch;
    else log_error("Cell height invalid after adjustment, ignoring modify_font cell_height");
    int line_height_adjustment = fg->fcm.cell_height - before_cell_height;
    if (fg->fcm.cell_height < MIN_HEIGHT) fatal("Line height too small: %u", fg->fcm.cell_height);
    if (fg->fcm.cell_height > MAX_DIM) fatal("Line height too large: %u", fg->fcm.cell_height);
    if (fg->fcm.cell_width < MIN_WIDTH) fatal("Cell width too small: %u", fg->fcm.cell_width);
    if (fg->fcm.cell_width > MAX_DIM) fatal("Cell width too large: %u", fg->fcm.cell_width);
#undef MIN_WIDTH
#undef MIN_HEIGHT
#undef MAX_DIM

    unsigned int baseline_before = fg->fcm.baseline;
#define A(which, dpi) adjust_metric(&fg->fcm.which, OPT(which).val, OPT(which).unit, fg->logical_dpi_##dpi);
    A(underline_thickness, y);
    A(underline_position, y);
    A(strikethrough_thickness, y);
    A(strikethrough_position, y);
    A(baseline, y);
#undef A

    if (baseline_before != fg->fcm.baseline) {
        int adjustment = fg->fcm.baseline - baseline_before;
        fg->fcm.baseline = adjust_ypos(baseline_before, fg->fcm.cell_height, adjustment);
        fg->fcm.underline_position = adjust_ypos(fg->fcm.underline_position, fg->fcm.cell_height, adjustment);
        fg->fcm.strikethrough_position = adjust_ypos(fg->fcm.strikethrough_position, fg->fcm.cell_height, adjustment);
    }

    fg->fcm.underline_position = MIN(fg->fcm.cell_height - 1, fg->fcm.underline_position);
    // ensure there is at least a couple of pixels available to render styled underlines
    // there should be at least one pixel on either side of the underline_position
    if (fg->fcm.underline_position > fg->fcm.baseline + 1 && fg->fcm.underline_position > fg->fcm.cell_height - 1)
        fg->fcm.underline_position = MAX(fg->fcm.baseline + 1, fg->fcm.cell_height - 1);
    if (line_height_adjustment > 1) {
        fg->fcm.baseline += MIN(fg->fcm.cell_height - 1, (unsigned)line_height_adjustment / 2);
        fg->fcm.underline_position += MIN(fg->fcm.cell_height - 1, (unsigned)line_height_adjustment / 2);
    }
}

static bool
face_has_codepoint(const void *face, char_type cp) {
    return glyph_id_for_codepoint(face, cp) > 0;
}

static bool
has_emoji_presentation(const CPUCell *c, const ListOfChars *lc) {
    bool is_text_presentation;
    CharProps cp;
    return c->is_multicell && lc->count && (cp = char_props_for(lc->chars[0])).is_emoji &&
           (((is_text_presentation = wcwidth_std(cp) < 2) && lc->count > 1 && lc->chars[1] == VS16) ||
            (!is_text_presentation && (lc->count == 1 || lc->chars[1] != VS15)));
}

bool
has_cell_text(bool (*has_codepoint)(const void *, char_type ch), const void *face, bool do_debug, const ListOfChars *lc) {
    RAII_ListOfChars(llc);
    if (!has_codepoint(face, lc->chars[0])) goto not_found;
    for (unsigned i = 1; i < lc->count; i++) {
        if (!char_props_for(lc->chars[i]).is_non_rendered) {
            ensure_space_for_chars(&llc, llc.count + 1);
            llc.chars[llc.count++] = lc->chars[i];
        }
    }
    if (llc.count == 0) return true;
    if (llc.count == 1) {
        if (has_codepoint(face, llc.chars[0])) return true;
        char_type ch = 0;
        if (hb_unicode_compose(hb_unicode_funcs_get_default(), lc->chars[0], llc.chars[0], &ch) && face_has_codepoint(face, ch)) return true;
        goto not_found;
    }
    for (unsigned i = 0; i < llc.count; i++) {
        if (!has_codepoint(face, llc.chars[i])) goto not_found;
    }
    return true;
not_found:
    if (do_debug) {
        debug("The font chosen by the OS for the text: ");
        debug("U+%x ", lc->chars[0]);
        for (unsigned i = 1; i < lc->count; i++) {
            if (lc->chars[i]) debug("U+%x ", lc->chars[i]);
        }
        debug("is ");
        PyObject_Print((PyObject *)face, stderr, 0);
        debug(" but it does not actually contain glyphs for that text\n");
    }
    return false;
}

static void
output_cell_fallback_data(const ListOfChars *lc, bool bold, bool italic, bool emoji_presentation, PyObject *face) {
    debug("U+%x ", lc->chars[0]);
    for (unsigned i = 1; i < lc->count; i++) debug("U+%x ", lc->chars[i]);
    if (bold) debug("bold ");
    if (italic) debug("italic ");
    if (emoji_presentation) debug("emoji_presentation ");
    if (PyLong_Check(face)) debug("using previous fallback font at index: ");
    PyObject_Print(face, stderr, 0);
    debug("\n");
}

PyObject *
iter_fallback_faces(FONTS_DATA_HANDLE fgh, ssize_t *idx) {
    FontGroup *fg = (FontGroup *)fgh;
    if (*idx + 1 < (ssize_t)fg->fallback_fonts_count) {
        *idx += 1;
        return fg->fonts[fg->first_fallback_font_idx + *idx].face;
    }
    return NULL;
}

static ssize_t
load_fallback_font(FontGroup *fg, const ListOfChars *lc, bool bold, bool italic, bool emoji_presentation) {
    if (fg->fallback_fonts_count > 100) {
        log_error("Too many fallback fonts");
        return MISSING_FONT;
    }
    ssize_t f;

    if (bold) f = italic ? fg->bi_font_idx : fg->bold_font_idx;
    else f = italic ? fg->italic_font_idx : fg->medium_font_idx;
    if (f < 0) f = fg->medium_font_idx;

    PyObject *face = create_fallback_face(fg->fonts[f].face, lc, bold, italic, emoji_presentation, (FONTS_DATA_HANDLE)fg);
    if (face == NULL) {
        PyErr_Print();
        return MISSING_FONT;
    }
    if (face == Py_None) {
        Py_DECREF(face);
        return MISSING_FONT;
    }
    if (global_state.debug_font_fallback) output_cell_fallback_data(lc, bold, italic, emoji_presentation, face);
    if (PyLong_Check(face)) {
        ssize_t ans = fg->first_fallback_font_idx + PyLong_AsSsize_t(face);
        Py_DECREF(face);
        return ans;
    }
    set_size_for_face(face, fg->fcm.cell_height, true, (FONTS_DATA_HANDLE)fg);

    ensure_space_for(fg, fonts, Font, fg->fonts_count + 1, fonts_capacity, 5, true);
    ssize_t ans = fg->first_fallback_font_idx + fg->fallback_fonts_count;
    Font *af = &fg->fonts[ans];
    if (!init_font(af, face, bold, italic, emoji_presentation)) fatal("Out of memory");
    Py_DECREF(face);
    fg->fallback_fonts_count++;
    fg->fonts_count++;
    return ans;
}

static size_t
chars_as_utf8(const ListOfChars *lc, char *buf, size_t bufsz, char_type zero_char) {
    size_t n;
    if (lc->count == 1) n = encode_utf8(lc->chars[0] ? lc->chars[0] : zero_char, buf);
    else {
        n = encode_utf8(lc->chars[0], buf);
        if (lc->chars[0] != '\t')
            for (unsigned i = 1; i < lc->count && n < bufsz - 4; i++) n += encode_utf8(lc->chars[i], buf + n);
    }
    buf[n] = 0;
    return n;
}

static bool
is_nerd_font_codepoint(char_type ch) {
    // The Private Use Area ranges of the glyph sets in Nerd Fonts
    switch (ch) {
        START_ALLOW_CASE_RANGE
        case 0xe000 ... 0xe00a:   // Pomicons
        case 0xe0a0 ... 0xe0d7:   // Powerline and Powerline Extra
        case 0xe200 ... 0xe2a9:   // Font Awesome Extension
        case 0xe300 ... 0xe3e3:   // Weather
        case 0xe5fa ... 0xe6b7:   // Seti-UI and Custom
        case 0xe700 ... 0xe8ef:   // Devicons
        case 0xea60 ... 0xec1e:   // Codicons
        case 0xed00 ... 0xf2ff:   // Font Awesome
        case 0xf300 ... 0xf381:   // Font Logos
        case 0xf400 ... 0xf533:   // Octicons
        case 0xf0001 ... 0xf1af0: // Material Design
            return true;
            END_ALLOW_CASE_RANGE
    }
    return false;
}

static ssize_t
fallback_font(FontGroup *fg, const CPUCell *cpu_cell, const GPUCell *gpu_cell, const ListOfChars *lc) {
    bool bold = gpu_cell->attrs.bold;
    bool italic = gpu_cell->attrs.italic;
    bool emoji_presentation = has_emoji_presentation(cpu_cell, lc);
    // Nerd Font icons are private use codepoints, whose glyph depends on the
    // font, not on the style. Looking for a bold or italic font covering one
    // tends to find an unrelated text font that happens to cover it, for
    // example Liberation Serif Italic for the check mark U+f00c. So ignore the
    // style, which also renders such icons the same way in every style. Other
    // private use codepoints are left alone, as they may be used by fonts
    // that do have styled variants.
    if ((bold || italic) && is_nerd_font_codepoint(lc->chars[0])) bold = italic = false;
    char style = emoji_presentation ? 'a' : 'A';
    if (bold) style += italic ? 3 : 2;
    else style += italic ? 1 : 0;
    char cell_text[4u * (MAX_NUM_CODEPOINTS_PER_CELL + 8u)] = {style};
    const size_t cell_text_len = 1 + chars_as_utf8(lc, cell_text + 1, arraysz(cell_text) - 1, ' ');
    fallback_font_map_t_itr fi = vt_get(&fg->fallback_font_map, cell_text);
    if (!vt_is_end(fi)) return fi.data->val;
    ssize_t idx = load_fallback_font(fg, lc, bold, italic, emoji_presentation);
    const char *alloced_key = strndup(cell_text, cell_text_len);
    if (alloced_key) vt_insert(&fg->fallback_font_map, alloced_key, idx);
    return idx;
}

static ssize_t
in_symbol_maps(FontGroup *fg, char_type ch) {
    for (size_t i = 0; i < num_symbol_maps; i++) {
        if (symbol_maps[i].left <= ch && ch <= symbol_maps[i].right) return fg->first_symbol_font_idx + symbol_maps[i].font_idx;
    }
    return NO_FONT;
}


static bool allow_use_of_box_fonts = true;

// Decides which 'font' to use for a given cell.
//
// Possible results:
// - NO_FONT
// - MISSING_FONT
// - BLANK_FONT
// - BOX_FONT
// - GLYPH_FONT
// - an index in the fonts list
static ssize_t
font_for_cell(
    FontGroup *fg, const CPUCell *cpu_cell, const GPUCell *gpu_cell, bool *is_main_font, bool *is_emoji_presentation, TextCache *tc, ListOfChars *lc) {
    *is_main_font = false;
    *is_emoji_presentation = false;
    text_in_cell(cpu_cell, tc, lc);
    START_ALLOW_CASE_RANGE
    ssize_t ans;
    switch (lc->chars[0]) {
        case 0:
        case '\t':
        case IMAGE_PLACEHOLDER_CHAR: return BLANK_FONT;
        case 0x2500 ... 0x2573:
        case 0x2574 ... 0x259f:
        case 0x25d6 ... 0x25d7:
        case 0x25cb:
        case 0x25c9:
        case 0x25cf:
        case 0x25dc ... 0x25e5:
        case 0x2800 ... 0x28ff:
        case 0xe0b0 ... 0xe0bf:
        case 0xe0d6 ... 0xe0d7:   // powerline box drawing
        case 0xee00 ... 0xee0b:   // fira code progress bar/spinner
        case 0x1fb00 ... 0x1fbae: // symbols for legacy computing
        case 0x1fbce ... 0x1fbef: // blocks, diagonals, circles (legacy computing)
        case 0x1cd00 ... 0x1cde5: // octants
        case 0x1cc1b ... 0x1cc2f: // box drawing variants, double diagonals, separated block quadrants (supplement)
        case 0x1cc30 ... 0x1cc3f: // twelfth and quarter circle arcs (supplement)
        case 0x1ce16 ... 0x1ce19: // box drawings light vertical T-junctions (supplement)
        case 0x1ce51 ... 0x1ceaf: // separated block sextants, sixteenth blocks, quarter parts (supplement)
        case 0xf5d0 ... 0xf60d:   // branch drawing characters
            if (allow_use_of_box_fonts) return BOX_FONT;
            /* fallthrough */
        default:
            // Glyphs registered with the glyph protocol, bound to the cell
            // when it was printed, take precedence over fonts
            if (cell_registered_glyph(cpu_cell, tc)) return GLYPH_FONT;
            // Optimisation to avoid rendering spaces, except in the case of
            // scaled multicells as the decorations there have to rendered
            // scaled as well.
            if (lc->count == 1 && (lc->chars[0] == ' ' || lc->chars[0] == 0x2002 /* en-space */) && (!cpu_cell->is_multicell || cpu_cell->scale == 1))
                return BLANK_FONT;
            *is_emoji_presentation = has_emoji_presentation(cpu_cell, lc);
            ans = in_symbol_maps(fg, lc->chars[0]);
            if (ans > -1) return ans;
            switch (gpu_cell->attrs.bold | (gpu_cell->attrs.italic << 1)) {
                case 0: ans = fg->medium_font_idx; break;
                case 1: ans = fg->bold_font_idx; break;
                case 2: ans = fg->italic_font_idx; break;
                case 3: ans = fg->bi_font_idx; break;
            }
            if (ans < 0) ans = fg->medium_font_idx;
            if (!*is_emoji_presentation && has_cell_text((bool (*)(const void *, char_type))face_has_codepoint, (fg->fonts + ans)->face, false, lc)) {
                *is_main_font = true;
                return ans;
            }
            return fallback_font(fg, cpu_cell, gpu_cell, lc);
    }
    END_ALLOW_CASE_RANGE
}

// Gives a unique (arbitrary) id to a box glyph
static glyph_index
box_glyph_id(char_type ch) {
    START_ALLOW_CASE_RANGE
    switch (ch) {
        case 0x2500 ... 0x25ff: return ch - 0x2500;             // IDs from 0x00 to 0xff
        case 0xe0b0 ... 0xee0b: return 0x100 + ch - 0xe0b0;     // IDs from 0x100 to 0xe5b
        case 0x2800 ... 0x28ff: return 0xf00 + ch - 0x2800;     // IDs from 0xf00 to 0xfff
        case 0x1fb00 ... 0x1fbae: return 0x1000 + ch - 0x1fb00; // IDs from 0x1000 to 0x10ae
        case 0x1fbce ... 0x1fbef: return 0x10af + ch - 0x1fbce; // IDs from 0x10af to 0x10e0 (34 chars)
        case 0x1cd00 ... 0x1cde5: return 0x1100 + ch - 0x1cd00; // IDs from 0x1100 to 0x11e5
        case 0x1cc1b ... 0x1cc2f: return 0x11e8 + ch - 0x1cc1b; // IDs from 0x11e8 to 0x11fc (21 chars)
        case 0x1cc30 ... 0x1cc3f: return 0x11fd + ch - 0x1cc30; // IDs from 0x11fd to 0x120c (16 chars)
        case 0x1ce16 ... 0x1ce19: return 0x120d + ch - 0x1ce16; // IDs from 0x120d to 0x1210 (4 chars)
        case 0x1ce51 ... 0x1ceaf: return 0x1211 + ch - 0x1ce51; // IDs from 0x1211 to 0x126e (95 chars)
        case 0xf5d0 ... 0xf60d: return 0x2000 + ch - 0xf5d0;    // IDs from 0x2000 to 0x203d
        default: return 0xffff;
    }
    END_ALLOW_CASE_RANGE
}

static PyObject *descriptor_for_idx = NULL;

void
render_alpha_mask(
    const uint8_t *alpha_mask, pixel *dest, const Region *src_rect, const Region *dest_rect, size_t src_stride, size_t dest_stride, pixel color_rgb) {
    const size_t src_width = src_rect->right > src_rect->left ? src_rect->right - src_rect->left : 0;
    const size_t dest_width = dest_rect->right > dest_rect->left ? dest_rect->right - dest_rect->left : 0;
    const size_t width = MIN(src_width, dest_width);
    if (!width) return;
    for (size_t sr = src_rect->top, dr = dest_rect->top; sr < src_rect->bottom && dr < dest_rect->bottom; sr++, dr++) {
        composite_alpha_mask(dest + dest_stride * dr + dest_rect->left, alpha_mask + src_stride * sr + src_rect->left, width, color_rgb);
    }
}

typedef struct GlyphRenderScratch {
    SpritePosition **sprite_positions;
    glyph_index *glyphs;
    size_t sz;
    ListOfChars *lc;
    hb_glyph_info_t *info;
    hb_glyph_position_t *positions;
    size_t info_capacity, positions_capacity;
} GlyphRenderScratch;
static GlyphRenderScratch global_glyph_render_scratch = {0};

static void
ensure_glyph_render_scratch_space(size_t sz) {
#define a global_glyph_render_scratch
    sz += 16;
    if (a.sz < sz) {
        free(a.glyphs);
        a.glyphs = malloc(sz * sizeof(a.glyphs[0]));
        if (!a.glyphs) fatal("Out of memory");
        free(a.sprite_positions);
        a.sprite_positions = malloc(sz * sizeof(SpritePosition *));
        if (!a.sprite_positions) fatal("Out of memory");
        a.sz = sz;
        if (!a.lc) {
            a.lc = alloc_list_of_chars();
            if (!a.lc) fatal("Out of memory");
        }
    }
#undef a
}

// HarfBuzz positions the glyphs of a right-to-left run for its visual order, which shape() reversed cluster by cluster,
// so the runs of equal cluster are copied last to first, each in its own order. The originals stay as they are, the
// shaped run cache keeps them.
static __attribute__((noinline)) void
copy_rtl_glyphs_in_visual_order(const hb_glyph_info_t *info, const hb_glyph_position_t *positions, unsigned num_glyphs) {
#define a global_glyph_render_scratch
    ensure_space_for(&a, info, hb_glyph_info_t, num_glyphs, info_capacity, 64, false);
    ensure_space_for(&a, positions, hb_glyph_position_t, num_glyphs, positions_capacity, 64, false);
    unsigned dest = 0;
    for (unsigned end = num_glyphs; end;) {
        unsigned start = end - 1;
        while (start && info[start - 1].cluster == info[end - 1].cluster) start--;
        for (unsigned i = start; i < end; i++, dest++) {
            a.info[dest] = info[i];
            a.positions[dest] = positions[i];
            a.glyphs[dest] = info[i].codepoint;
        }
        end = start;
    }
#undef a
}

static float
effective_scale(RunFont rf) {
    float ans = MAX(1u, rf.scale);
    if (rf.subscale_n && rf.subscale_d && rf.subscale_n < rf.subscale_d) { ans *= ((float)rf.subscale_n) / rf.subscale_d; }
    return ans;
}

static float
scaled_cell_dimensions(RunFont rf, unsigned *width, unsigned *height) {
    float frac = MAX(effective_scale(rf), MIN(4.f, (float)*width) / *width);
    *width = (unsigned)ceilf(frac * *width);
    *height = (unsigned)ceilf(frac * *height);
    return frac;
}

static float
apply_scale_to_font_group(FontGroup *fg, RunFont *rf) {
    unsigned int scaled_cell_width = fg->fcm.cell_width, scaled_cell_height = fg->fcm.cell_height;
    float scale = rf ? scaled_cell_dimensions(*rf, &scaled_cell_width, &scaled_cell_height) : 1.f;
    scaled_font_map_t_itr i = vt_get(&fg->scaled_font_map, scale);
    ScaledFontData sfd;
#define apply_scaling(which_fg)                                                                            \
    if (!face_apply_scaling(medium_font->face, (FONTS_DATA_HANDLE)(which_fg))) {                           \
        if (PyErr_Occurred()) PyErr_Print();                                                               \
        fatal("Could not apply scale of %f to font group at size: %f", scale, (which_fg)->font_sz_in_pts); \
    }

    if (vt_is_end(i)) {
        Font *medium_font = &fg->fonts[fg->medium_font_idx];
        FontGroup copy = {.fcm = fg->fcm, .logical_dpi_x = fg->logical_dpi_x, .logical_dpi_y = fg->logical_dpi_y};
        copy.fcm.cell_width = scaled_cell_width;
        copy.fcm.cell_height = scaled_cell_height;
        copy.font_sz_in_pts = scale * fg->font_sz_in_pts;
        apply_scaling(&copy);
        calc_cell_metrics(&copy, medium_font->face);
        if (copy.fcm.cell_width > scaled_cell_width || copy.fcm.cell_height > scaled_cell_height) {
            float wfrac = (float)copy.fcm.cell_width / scaled_cell_width, hfrac = (float)copy.fcm.cell_height / scaled_cell_height;
            float frac = MIN(wfrac, hfrac);
            copy.font_sz_in_pts *= frac;
            while (true) {
                apply_scaling(&copy);
                calc_cell_metrics(&copy, medium_font->face);
                if (copy.fcm.cell_width <= scaled_cell_width && copy.fcm.cell_height <= scaled_cell_height) break;
                if (copy.font_sz_in_pts <= 1) break;
                copy.font_sz_in_pts -= 0.1;
            }
        }
        sfd.fcm = copy.fcm;
        sfd.font_sz_in_pts = copy.font_sz_in_pts;
        sfd.fcm.cell_width = scaled_cell_width;
        sfd.fcm.cell_height = scaled_cell_height;
        if (vt_is_end(vt_insert(&fg->scaled_font_map, scale, sfd))) fatal("Out of memory inserting scaled font data into map");
        apply_scaling(fg);
    } else sfd = i.data->val;
    fg->font_sz_in_pts = sfd.font_sz_in_pts;
    fg->fcm = sfd.fcm;
    return scale;
#undef apply_scaling
}

// The size in pixels of a sprite, including the extra row for the underline exclusion zone
static unsigned
sprite_size_with_exclusion_zone(FontCellMetrics fcm) {
    return fcm.cell_width * (fcm.cell_height + 1);
}

static pixel *
pointer_to_space_for_last_sprite(Canvas *canvas, FontCellMetrics fcm, unsigned *sz) {
    *sz = sprite_size_with_exclusion_zone(fcm);
    return canvas->buf + (canvas->size_in_bytes / sizeof(canvas->buf[0]) - *sz);
}

static pixel *
extract_cell_from_canvas(FontGroup *fg, unsigned int i, unsigned int num_cells) {
    unsigned sz;
    pixel *ans = pointer_to_space_for_last_sprite(&fg->canvas, fg->fcm, &sz);
    pixel *dest = ans, *src = fg->canvas.buf + (i * fg->fcm.cell_width);
    unsigned int stride = fg->fcm.cell_width * num_cells;
    for (unsigned int r = 0; r < fg->fcm.cell_height; r++, dest += fg->fcm.cell_width, src += stride)
        memcpy(dest, src, fg->fcm.cell_width * sizeof(fg->canvas.buf[0]));
    memset(ans + sz - fg->fcm.cell_width, 0, fg->fcm.cell_width * sizeof(ans[0])); // underline_exclusion
    return ans;
}

static void
calculate_regions_for_line(RunFont rf, unsigned cell_height, Region *src, Region *dest) {
    unsigned src_height = src->bottom;
    Region src_in_full_coords = *src;
    unsigned full_dest_height = cell_height * rf.scale;
    if (rf.subscale_n && rf.subscale_d) {
        switch (rf.align.vertical) {
            case 0: break; // top aligned no change
            case 1:        // bottom aligned
                src_in_full_coords.top = full_dest_height - src_height;
                src_in_full_coords.bottom = full_dest_height;
                break;
            case 2: // centered
                src_in_full_coords.top = (full_dest_height - src_height) / 2;
                src_in_full_coords.bottom = src_in_full_coords.top + src_height;
                break;
        }
    }
    Region dest_in_full_coords = {.top = rf.multicell_y * cell_height, .bottom = (rf.multicell_y + 1) * cell_height};
    unsigned intersection_top = MAX(src_in_full_coords.top, dest_in_full_coords.top);
    unsigned intersection_bottom = MIN(src_in_full_coords.bottom, dest_in_full_coords.bottom);
    unsigned src_top_delta = intersection_top - src_in_full_coords.top, src_bottom_delta = src_in_full_coords.bottom - intersection_bottom;
    src->top += src_top_delta;
    src->bottom = src->bottom > src_bottom_delta ? src->bottom - src_bottom_delta : 0;
    unsigned dest_top_delta = intersection_top - dest_in_full_coords.top, dest_bottom_delta = dest_in_full_coords.bottom - intersection_bottom;
    dest->top = dest_top_delta;
    dest->bottom = cell_height > dest_bottom_delta ? cell_height - dest_bottom_delta : 0;
}

static pixel *
extract_cell_region(Canvas *canvas, unsigned i, Region *src, const Region *dest, unsigned src_width, FontCellMetrics unscaled_metrics) {
    src->left = i * unscaled_metrics.cell_width;
    src->right = MIN(src_width, src->left + unscaled_metrics.cell_width);
    unsigned sz;
    pixel *ans = pointer_to_space_for_last_sprite(canvas, unscaled_metrics, &sz);
    memset(ans, 0, sz * sizeof(ans[0]));
    unsigned width = MIN(src->right - src->left, unscaled_metrics.cell_width);
    for (unsigned srcy = src->top, desty = dest->top; srcy < src->bottom && desty < dest->bottom; srcy++, desty++) {
        pixel *srcp = canvas->buf + srcy * src_width, *destp = ans + desty * unscaled_metrics.cell_width;
        memcpy(destp, srcp + src->left, width * sizeof(destp[0]));
    }
    return ans;
}

static void
set_cell_sprite(GPUCell *cell, const SpritePosition *sp) {
    cell->sprite_idx = sp->idx & SPRITE_INDEX_MASK;
    if (sp->colored) cell->sprite_idx |= SPRITE_COLORED_FLAG;
    if (sp->fg_mix) cell->sprite_idx |= SPRITE_FG_MIX_FLAG;
}

static Region
map_scaled_decoration_geometry(DecorationGeometry sdg, Region src, Region dest) {
    unsigned scaled_top = MAX(sdg.top, src.top), scaled_bottom = MIN(sdg.top + sdg.height, src.bottom);
    unsigned unscaled_top = dest.top + (scaled_top - src.top);
    unsigned unscaled_bottom = unscaled_top + (scaled_bottom > scaled_top ? scaled_bottom - scaled_top : 0);
    unscaled_bottom = MIN(unscaled_bottom, dest.bottom);
    /*printf("src: (%u, %u) dest: (%u, %u) sdg: (%u, %u) scaled: (%u, %u) unscaled: (%u, %u)\n",*/
    /*    src.top, src.bottom, dest.top, dest.bottom, sdg.top, sdg.top + sdg.height, scaled_top, scaled_bottom, unscaled_top, unscaled_bottom);*/
    return (Region){.top = unscaled_top, .bottom = MAX(unscaled_top, unscaled_bottom)};
}

static void
render_scaled_decoration(FontCellMetrics unscaled_metrics, FontCellMetrics scaled_metrics, uint8_t *alpha_mask, pixel *output, Region src, Region dest) {
    memset(output, 0, sizeof(output[0]) * unscaled_metrics.cell_width * (unscaled_metrics.cell_height + 1));
    unsigned src_limit = MIN(scaled_metrics.cell_height, src.bottom), dest_limit = MIN(unscaled_metrics.cell_height, dest.bottom);
    unsigned cell_width = MIN(scaled_metrics.cell_width, unscaled_metrics.cell_width);
    for (unsigned srcy = src.top, desty = dest.top; srcy < src_limit && desty < dest_limit; srcy++, desty++) {
        // the output was zeroed above so this sets destp[x] = 0xffffff00 | srcp[x]
        composite_alpha_mask(output + cell_width * desty, alpha_mask + cell_width * srcy, cell_width, 0xffffff);
    }
}

static sprite_index
render_decorations(FontGroup *fg, Region src, Region dest, FontCellMetrics scaled_metrics, DecorationGeometry *underline_region) {
    *underline_region = (DecorationGeometry){0};
    if ((src.bottom == src.top) || (dest.bottom == dest.top)) return 0; // no overlap
    const FontCellMetrics unscaled_metrics = fg->fcm;
    scaled_metrics.cell_width = unscaled_metrics.cell_width;
    RAII_ALLOC(uint8_t, alpha_mask, malloc((size_t)scaled_metrics.cell_height * scaled_metrics.cell_width));
    RAII_ALLOC(pixel, buf, malloc(sizeof(pixel) * unscaled_metrics.cell_width * (unscaled_metrics.cell_height + 1)));
    if (!alpha_mask || !buf) fatal("Out of memory");
    sprite_index ans = 0;
    bool is_underline = false;
    uint32_t underline_top = unscaled_metrics.cell_height, underline_bottom = 0;
#define do_one(call)                                                                                           \
    {                                                                                                          \
        memset(alpha_mask, 0, sizeof(alpha_mask[0]) * scaled_metrics.cell_width * scaled_metrics.cell_height); \
        DecorationGeometry sdg = call;                                                                         \
        render_scaled_decoration(unscaled_metrics, scaled_metrics, alpha_mask, buf, src, dest);                \
        sprite_index q = current_send_sprite_to_gpu(fg, buf, (DecorationMetadata){0}, scaled_metrics);         \
        if (!ans) ans = q;                                                                                     \
        if (is_underline) {                                                                                    \
            Region r = map_scaled_decoration_geometry(sdg, src, dest);                                         \
            if (r.top < underline_top) underline_top = r.top;                                                  \
            if (r.bottom > underline_bottom) underline_bottom = r.bottom;                                      \
        };                                                                                                     \
    }

    do_one(add_strikethrough(alpha_mask, scaled_metrics));
    is_underline = true;
    do_one(add_straight_underline(alpha_mask, scaled_metrics));
    do_one(add_double_underline(alpha_mask, scaled_metrics));
    do_one(add_curl_underline(alpha_mask, scaled_metrics));
    do_one(add_dotted_underline(alpha_mask, scaled_metrics));
    do_one(add_dashed_underline(alpha_mask, scaled_metrics));

    underline_bottom = MIN(underline_bottom, unscaled_metrics.cell_height);
    if (underline_top < underline_bottom) {
        underline_region->top = underline_top;
        underline_region->height = underline_bottom - underline_top;
    }
    return ans;
#undef do_one
}

static DecorationMetadata
index_for_decorations(FontGroup *fg, RunFont rf, Region src, Region dest, FontCellMetrics scaled_metrics) {
    const DecorationsKey key = {
        .scale = rf.scale,
        .subscale_n = rf.subscale_n,
        .subscale_d = rf.subscale_d,
        .align = rf.align.val,
        .multicell_y = rf.multicell_y,
        .u1 = 0,
        .u2 = 0,
        .u3 = 0};
    decorations_index_map_t_itr i = vt_get(&fg->decorations_index_map, key);
    if (!vt_is_end(i)) return i.data->val;
    DecorationMetadata val;
    val.start_idx = render_decorations(fg, src, dest, scaled_metrics, &val.underline_region);
    if (vt_is_end(vt_insert(&fg->decorations_index_map, key, val))) fatal("Out of memory");
    return val;
}

static void
render_box_cell(FontGroup *fg, RunFont rf, CPUCell *cpu_cell, GPUCell *gpu_cell, const TextCache *tc) {
    ensure_glyph_render_scratch_space(64);
    text_in_cell(cpu_cell, tc, global_glyph_render_scratch.lc);
    ensure_glyph_render_scratch_space(rf.scale * global_glyph_render_scratch.lc->count);
    unsigned num_glyphs = 0, num_cells = rf.scale;
    for (unsigned i = 0; i < global_glyph_render_scratch.lc->count; i++) {
        glyph_index glyph = box_glyph_id(global_glyph_render_scratch.lc->chars[i]);
        if (glyph != 0xffff) global_glyph_render_scratch.glyphs[num_glyphs++] = glyph;
        else global_glyph_render_scratch.lc->chars[i] = 0;
    }
#define failed                                                               \
    {                                                                        \
        if (PyErr_Occurred()) PyErr_Print();                                 \
        for (unsigned i = 0; i < num_cells; i++) gpu_cell[i].sprite_idx = 0; \
        return;                                                              \
    }
    if (!num_glyphs) failed;
    bool all_rendered = true;
#define sp global_glyph_render_scratch.sprite_positions
    for (unsigned ligature_index = 0; ligature_index < num_cells; ligature_index++) {
        sp[ligature_index] = sprite_position_for(fg, rf, global_glyph_render_scratch.glyphs, num_glyphs, ligature_index, num_cells, false);
        if (sp[ligature_index] == NULL) failed;
        sp[ligature_index]->colored = false;
        if (!sp[ligature_index]->rendered) all_rendered = false;
    }
    if (all_rendered) {
        for (unsigned i = 0; i < num_cells; i++) set_cell_sprite(gpu_cell + i, sp[i]);
        return;
    }
    FontCellMetrics unscaled_metrics = fg->fcm;
    // must be calculated before apply_scale_to_font_group() as it changes fg->font_sz_in_pts
    const double line_scale = line_thickness_scale_for_font_size((FONTS_DATA_HANDLE)fg);
    float scale = apply_scale_to_font_group(fg, &rf);
    reserve_canvas(fg, num_glyphs + 1, rf.scale, 0); // the alpha mask is rendered into at the scaled size
    FontCellMetrics scaled_metrics = fg->fcm;
    if (scale != 1) apply_scale_to_font_group(fg, NULL);
    unsigned mask_stride = scaled_metrics.cell_width * num_glyphs, right_shift = 0;
    if (rf.subscale_n && rf.subscale_d && rf.align.horizontal && scaled_metrics.cell_width <= unscaled_metrics.cell_width) {
        int delta = unscaled_metrics.cell_width * num_cells - mask_stride;
        if (rf.align.horizontal == 2) delta /= 2;
        if (delta > 0) {
            right_shift = delta;
            mask_stride += delta;
        }
    }
    // The canvas holds the image of the cells, at a stride of mask_stride, and at its end the space cells are extracted
    // to, see pointer_to_space_for_last_sprite(). Extracting reads up to num_cells unscaled cell widths into each row,
    // which can be more than mask_stride.
    const size_t image_size = (size_t)MAX(mask_stride, unscaled_metrics.cell_width * num_cells) * scaled_metrics.cell_height;
    reserve_canvas(fg, num_glyphs + 1, rf.scale, sizeof(pixel) * (image_size + sprite_size_with_exclusion_zone(unscaled_metrics)));
    memset(fg->canvas.buf, 0, sizeof(pixel) * image_size);
    Region src = {.right = scaled_metrics.cell_width, .bottom = scaled_metrics.cell_height}, dest = src;
    for (unsigned i = 0, cnum = 0; i < num_glyphs; i++) {
        unsigned int ch = global_glyph_render_scratch.lc->chars[cnum++];
        while (!ch) ch = global_glyph_render_scratch.lc->chars[cnum++];
        render_box_char(ch, fg->canvas.alpha_mask, src.right, src.bottom, fg->logical_dpi_x, fg->logical_dpi_y, scale * line_scale);
        dest.left = i * scaled_metrics.cell_width + right_shift;
        dest.right = dest.left + scaled_metrics.cell_width;
        render_alpha_mask(fg->canvas.alpha_mask, fg->canvas.buf, &src, &dest, src.right, mask_stride, 0xffffff);
    }
    src.right = mask_stride;
    dest = src;
    dest.right = unscaled_metrics.cell_width * num_cells;
    /*printf("Rendered char sz: (%u, %u)\n", src.right, src.bottom); dump_sprite(fg->canvas.buf, src.right, src.bottom);*/
    calculate_regions_for_line(rf, unscaled_metrics.cell_height, &src, &dest);
    DecorationMetadata dm = index_for_decorations(fg, rf, src, dest, scaled_metrics);
    /*printf("width: %u height: %u unscaled_cell_width: %u unscaled_cell_height: %u src.top: %u src.bottom: %u num_cells: %u\n", width, height,
     * fg->fcm.cell_width, fg->fcm.cell_height, src.top, src.bottom, num_cells);*/
    for (unsigned i = 0; i < num_cells; i++) {
        if (!sp[i]->rendered) {
            pixel *b = extract_cell_region(&fg->canvas, i, &src, &dest, mask_stride, unscaled_metrics);
            /*printf("cell %u src -> dest: (%u %u) -> (%u %u)\n", i, src.left, src.right, dest.left, dest.right);*/
            sp[i]->idx = current_send_sprite_to_gpu(fg, b, dm, scaled_metrics);
            if (!sp[i]->idx) failed;
            /*dump_sprite(b, unscaled_metrics.cell_width, unscaled_metrics.cell_height);*/
            sp[i]->rendered = true;
            sp[i]->colored = false;
        }
        set_cell_sprite(gpu_cell + i, sp[i]);
        /*printf("Sprite %u: pos: %u sz: (%u, %u)\n", i, sp[i]->idx, fg->fcm.cell_width, fg->fcm.cell_height); dump_sprite(b, fg->fcm.cell_width,
         * fg->fcm.cell_height);*/
    }
#undef sp
#undef failed
}

// Glyph protocol {{{
static inline uint8_t
unpremultiply(uint8_t c, uint8_t a) {
    if (!a) return 0;
    const unsigned v = ((unsigned)c * 255u + a / 2u) / a;
    return v > 255u ? 255u : (uint8_t)v;
}

// Write the rendered glyph into the canvas, at the specified offset. For
// glyphs that mix the foreground color and fixed colors, also write the
// foreground weight, relative to the alpha, into fg_canvas.
static void
copy_registered_glyph_to_canvas(const VGRender *r, pixel *canvas, pixel *fg_canvas, unsigned stride, unsigned x_offset) {
    for (unsigned y = 0; y < r->height; y++) {
        pixel *dest = canvas + (size_t)y * stride + x_offset, *fg_dest = fg_canvas ? fg_canvas + (size_t)y * stride + x_offset : NULL;
        for (unsigned x = 0; x < r->width; x++) {
            const size_t i = (size_t)y * r->width + x;
            if (!r->color) {
                dest[x] = 0xffffff00u | r->fg[i];
                continue;
            }
            const uint8_t *c = r->color + 4 * i, a = c[3];
            dest[x] = ((pixel)unpremultiply(c[0], a) << 24) | ((pixel)unpremultiply(c[1], a) << 16) | ((pixel)unpremultiply(c[2], a) << 8) | a;
            if (fg_dest) fg_dest[x] = 0xffffff00u | unpremultiply(r->fg[i], a);
        }
    }
}

static bool
push_hole(SpriteHoles *h, sprite_index idx) {
    if (h->count >= h->capacity) {
        const size_t cap = MAX(64u, h->capacity * 2);
        sprite_index *items = realloc(h->items, cap * sizeof(items[0]));
        if (!items) return false;
        h->items = items;
        h->capacity = cap;
    }
    h->items[h->count++] = idx;
    return true;
}

// Allocate a slot in the sprite map for a glyph sprite, or two adjacent slots
// in the same row if pair is true, reusing freed slots. Returns 0 on failure.
static sprite_index
alloc_glyph_sprite_slot(FontGroup *fg, bool pair) {
    if (pair) {
        if (fg->pair_holes.count) return fg->pair_holes.items[--fg->pair_holes.count];
        if (fg->sprite_tracker.x + 1 >= fg->sprite_tracker.xnum) {
            // The slot at the end of the row cannot start a pair
            const sprite_index skipped = current_sprite_index(&fg->sprite_tracker);
            if (!do_increment(fg)) return 0;
            push_hole(&fg->single_holes, skipped);
        }
        const sprite_index ans = current_sprite_index(&fg->sprite_tracker);
        if (!do_increment(fg) || !do_increment(fg)) return 0;
        return ans;
    }
    if (fg->single_holes.count) return fg->single_holes.items[--fg->single_holes.count];
    if (fg->pair_holes.count) {
        const sprite_index ans = fg->pair_holes.items[--fg->pair_holes.count];
        if (!push_hole(&fg->single_holes, ans + 1)) return 0;
        return ans;
    }
    const sprite_index ans = current_sprite_index(&fg->sprite_tracker);
    if (!do_increment(fg)) return 0;
    return ans;
}

static void
free_glyph_sprites(FontGroup *fg, uint64_t content_hash) {
    glyph_sprites_map_itr i = vt_get(&fg->glyph_sprites, content_hash);
    if (vt_is_end(i)) return;
    GlyphSprites *gs = i.data->val;
    for (size_t k = 0; k < gs->count; k++) {
        glyph_sprite_map_itr si = vt_get(&fg->glyph_sprite_positions, gs->keys[k]);
        if (vt_is_end(si)) continue;
        const GlyphSpriteValue *v = &si.data->val;
        if (v->num_slots) {
            // If pushing fails the slot is leaked, which is harmless
            push_hole(v->num_slots > 1 ? &fg->pair_holes : &fg->single_holes, v->sp.idx);
            fg->glyph_protocol_sprite_count -= MIN(fg->glyph_protocol_sprite_count, (size_t)v->num_slots);
            // The window may have been closed already
            GlyphRegistry *owner = glyph_registry_for_id(v->owner);
            if (owner) owner->sprite_slots -= MIN(owner->sprite_slots, (size_t)v->num_slots);
        }
        vt_erase_itr(&fg->glyph_sprite_positions, si);
    }
    free(gs->keys);
    free(gs);
    vt_erase_itr(&fg->glyph_sprites, i);
}

// Called when a glyph registered with the glyph protocol is freed. At that
// point no cell uses the glyph, so its sprites can be reused. Lines that used
// it have had their text changed and so are dirty and will be re-rendered
// before their render data is next used.
static void
on_vector_glyph_freed(uint64_t content_hash) {
    for (size_t i = 0; i < num_font_groups; i++) free_glyph_sprites(font_groups + i, content_hash);
}

// Create the entry for a sprite, the caller must ensure it does not exist
static GlyphSpriteValue *
create_glyph_sprite(FontGroup *fg, GlyphSpriteKey key) {
    GlyphSprites *gs;
    glyph_sprites_map_itr it = vt_get(&fg->glyph_sprites, key.hash);
    if (vt_is_end(it)) {
        gs = calloc(1, sizeof(GlyphSprites));
        if (!gs) return NULL;
        if (vt_is_end(vt_insert(&fg->glyph_sprites, key.hash, gs))) {
            free(gs);
            return NULL;
        }
    } else gs = it.data->val;
    if (gs->count >= gs->capacity) {
        const size_t cap = MAX(8u, gs->capacity * 2);
        GlyphSpriteKey *k = realloc(gs->keys, cap * sizeof(k[0]));
        if (!k) return NULL;
        gs->keys = k;
        gs->capacity = cap;
    }
    glyph_sprite_map_itr si = vt_insert(&fg->glyph_sprite_positions, key, (GlyphSpriteValue){0});
    if (vt_is_end(si)) return NULL;
    gs->keys[gs->count++] = key;
    return &si.data->val;
}

static size_t
num_glyph_sprite_entries(FontGroup *fg, uint64_t hash) {
    glyph_sprites_map_itr it = vt_get(&fg->glyph_sprites, hash);
    return vt_is_end(it) ? 0 : it.data->val->count;
}

// Render the glyph registered for the codepoint of cpu_cell into num_cols
// cells, the glyph being rendered into an area of glyph_width scaled cells
static void
render_registered_glyph(FontGroup *fg, RunFont rf, CPUCell *cpu_cell, GPUCell *gpu_cells, unsigned num_cols, unsigned glyph_width, const TextCache *tc) {
#define failed                                                                           \
    {                                                                                    \
        if (PyErr_Occurred()) PyErr_Print();                                             \
        for (unsigned i = 0; i < num_cols; i++) gpu_cells[i].sprite_idx = MISSING_GLYPH; \
        return;                                                                          \
    }
    const VGGlyph *g = cell_registered_glyph(cpu_cell, tc);
    GlyphRegistry *owner = tc_glyph_registry(tc);
    if (!g || num_cols > UINT8_MAX) failed;
    const uint8_t subscale = ((rf.subscale_n & 0xf) << 4) | (rf.subscale_d & 0xf);
    GlyphSpriteKey keys[UINT8_MAX];
    GlyphSpriteValue *values[UINT8_MAX];
    unsigned num_missing = 0;
    for (unsigned i = 0; i < num_cols; i++) {
        keys[i] = (GlyphSpriteKey){
            .hash = g->content_hash,
            .col = i,
            .num_cols = num_cols,
            .scale = rf.scale,
            .subscale = subscale,
            .multicell_y = rf.multicell_y,
            .align = rf.align.val};
        glyph_sprite_map_itr si = vt_get(&fg->glyph_sprite_positions, keys[i]);
        values[i] = vt_is_end(si) ? NULL : &si.data->val;
        if (!values[i]) num_missing++;
    }
    if (!num_missing) {
        for (unsigned i = 0; i < num_cols; i++) set_cell_sprite(gpu_cells + i, &values[i]->sp);
        return;
    }
    // Bound the sprites a glyph, a window and all windows can use, before creating anything
    const char *limit = NULL;
    if (num_glyph_sprite_entries(fg, g->content_hash) + num_missing > MAX_GLYPH_PROTOCOL_ENTRIES_PER_GLYPH) limit = "glyph";
    else if (owner->sprite_slots + 2 * num_missing > MAX_GLYPH_PROTOCOL_SPRITES_PER_WINDOW) limit = "window";
    else if (fg->glyph_protocol_sprite_count + 2 * num_missing > MAX_GLYPH_PROTOCOL_SPRITES) limit = "all windows";
    if (limit) {
        static monotonic_t last_warned = 0;
        const monotonic_t now = monotonic();
        if (!last_warned || now - last_warned > s_double_to_monotonic_t(60.0)) {
            log_error("Too many sprites used by glyphs registered with the glyph protocol in %s, not rendering more of them", limit);
            last_warned = now;
        }
        failed;
    }
    // The values are stored in a hash map, so insertions can invalidate pointers to them
    for (unsigned i = 0; i < num_cols; i++) {
        if (!values[i] && !create_glyph_sprite(fg, keys[i])) {
            PyErr_NoMemory();
            failed;
        }
    }
    for (unsigned i = 0; i < num_cols; i++) {
        glyph_sprite_map_itr si = vt_get(&fg->glyph_sprite_positions, keys[i]);
        if (vt_is_end(si)) failed;
        values[i] = &si.data->val;
    }
#define sp(i) (&values[i]->sp)
    const FontCellMetrics unscaled_metrics = fg->fcm;
    const float scale = apply_scale_to_font_group(fg, &rf);
    const FontCellMetrics scaled_metrics = fg->fcm;
    if (scale != 1) apply_scale_to_font_group(fg, NULL);
    const unsigned glyph_w = scaled_metrics.cell_width * glyph_width, glyph_h = scaled_metrics.cell_height;
    const unsigned full_width = unscaled_metrics.cell_width * num_cols;
    unsigned right_shift = 0;
    if (rf.subscale_n && rf.subscale_d && rf.align.horizontal && glyph_w < full_width) {
        right_shift = full_width - glyph_w;
        if (rf.align.horizontal == 2) right_shift /= 2;
    }
    const unsigned stride = MAX(glyph_w + right_shift, full_width);
    // The canvas holds the image of the glyph, at a stride of stride, and at its end the space cells are extracted to,
    // see pointer_to_space_for_last_sprite()
    const size_t image_size = (size_t)stride * glyph_h, layout_size_in_bytes = sizeof(pixel) * (image_size + sprite_size_with_exclusion_zone(unscaled_metrics));
    reserve_canvas(fg, num_cols + 1, rf.scale, layout_size_in_bytes);
    memset(fg->canvas.buf, 0, sizeof(pixel) * image_size);
    VGRender r;
    switch (vg_render(g, glyph_w, glyph_h, &r)) {
        case VG_RENDER_OK: break;
        case VG_RENDER_OUT_OF_MEMORY: PyErr_NoMemory(); failed;
        case VG_RENDER_TOO_COMPLEX:
            // Remember the failure so the glyph is not rendered again
            for (unsigned i = 0; i < num_cols; i++) {
                if (!values[i]->sp.rendered) {
                    values[i]->sp = (SpritePosition){.idx = MISSING_GLYPH, .rendered = true};
                    values[i]->num_slots = 0;
                }
                set_cell_sprite(gpu_cells + i, &values[i]->sp);
            }
            return;
    }
    const bool fg_mix = r.color && r.fg;
    // The foreground weights use the same layout as the canvas, which can be much smaller than the canvas
    RAII_ALLOC(pixel, fg_buf, fg_mix ? calloc(1, layout_size_in_bytes) : NULL);
    if (fg_mix && !fg_buf) {
        vg_render_free(&r);
        PyErr_NoMemory();
        failed;
    }
    copy_registered_glyph_to_canvas(&r, fg->canvas.buf, fg_buf, stride, right_shift);
    const bool colored = r.color != NULL;
    vg_render_free(&r);
    Region src = {.right = stride, .bottom = glyph_h}, dest = src;
    dest.right = full_width;
    calculate_regions_for_line(rf, unscaled_metrics.cell_height, &src, &dest);
    const DecorationMetadata dm = index_for_decorations(fg, rf, src, dest, scaled_metrics);
    Canvas fg_canvas = {.buf = fg_buf, .size_in_bytes = layout_size_in_bytes};
    for (unsigned i = 0; i < num_cols; i++) {
        if (!sp(i)->rendered) {
            // The foreground weight sprite of a glyph with foreground mixing
            // must be in the same row of the sprite map, directly to the right
            const sprite_index idx = alloc_glyph_sprite_slot(fg, fg_mix);
            if (!idx) failed;
            Region s = src;
            pixel *b = extract_cell_region(&fg->canvas, i, &s, &dest, stride, unscaled_metrics);
            upload_sprite(fg, idx, b, dm, scaled_metrics);
            if (fg_mix) {
                s = src;
                b = extract_cell_region(&fg_canvas, i, &s, &dest, stride, unscaled_metrics);
                upload_sprite(fg, idx + 1, b, (DecorationMetadata){0}, scaled_metrics);
            }
            fg->glyph_protocol_sprite_count += fg_mix ? 2 : 1;
            owner->sprite_slots += fg_mix ? 2 : 1;
            values[i]->owner = owner->id;
            values[i]->num_slots = fg_mix ? 2 : 1;
            sp(i)->idx = idx;
            sp(i)->rendered = true;
            sp(i)->colored = colored;
            sp(i)->fg_mix = fg_mix;
        }
        set_cell_sprite(gpu_cells + i, sp(i));
    }
#undef sp
#undef failed
}
// }}}

// Stored in the shaped run cache key byte, which the guessed path fills with OPT(force_ltr), so DIRECTION_LTR must stay 1
typedef enum { DIRECTION_GUESS, DIRECTION_LTR, DIRECTION_RTL } ShapeDirection;

static void
load_hb_buffer(CPUCell *first_cpu_cell, index_type num_cells, const TextCache *tc, ListOfChars *lc) {
    size_t num = 0;
    uint32_t num_cells_done = 0;
    hb_buffer_clear_contents(harfbuzz_buffer);
    // Although hb_buffer_add_codepoints is supposedly an append, we have to
    // add all text in one call otherwise it breaks shaping, presumably because
    // of context??
    for (; num_cells; first_cpu_cell++, num_cells--) {
        if (first_cpu_cell->is_multicell && first_cpu_cell->x) continue;
        text_in_cell(first_cpu_cell, tc, lc);
        ensure_space_for((&shape_buffer), codepoints, shape_buffer.codepoints[0], lc->count + num, capacity, 512, false);
        ensure_space_for((&shape_buffer), cells_at, shape_buffer.cells_at[0], lc->count + num + 1, cells_at_capacity, 512, false);
        memcpy(shape_buffer.codepoints + num, lc->chars, lc->count * sizeof(shape_buffer.codepoints[0]));
        const uint32_t width = first_cpu_cell->is_multicell ? first_cpu_cell->width * first_cpu_cell->scale : 1;
        for (size_t i = 0; i < lc->count; i++) {
            shape_buffer.cells_at[num + i].ending_by = num_cells_done;
            shape_buffer.cells_at[num + i].starting_before = i ? num_cells_done + width : num_cells_done;
        }
        num += lc->count;
        num_cells_done += width;
    }
    ensure_space_for((&shape_buffer), cells_at, shape_buffer.cells_at[0], num + 1, cells_at_capacity, 512, false);
    shape_buffer.cells_at[num].ending_by = num_cells_done;
    shape_buffer.cells_at[num].starting_before = num_cells_done;
    shape_buffer.num_codepoints = num;
    hb_buffer_add_codepoints(harfbuzz_buffer, shape_buffer.codepoints, num, 0, num);
    hb_buffer_guess_segment_properties(harfbuzz_buffer);
    if (OPT(force_ltr)) hb_buffer_set_direction(harfbuzz_buffer, HB_DIRECTION_LTR);
}


static void
render_filled_sprite(pixel *buf, unsigned num_glyphs, FontCellMetrics scaled_metrics, unsigned num_scaled_cells) {
    if (num_scaled_cells > num_glyphs) {
        memset(buf, 0xff, sizeof(buf[0]) * num_glyphs * scaled_metrics.cell_width);
        memset(buf + num_glyphs * scaled_metrics.cell_width, 0, sizeof(buf[0]) * (num_scaled_cells - num_glyphs) * scaled_metrics.cell_width);
        for (unsigned y = 1; y < scaled_metrics.cell_height; y++)
            memcpy(buf + scaled_metrics.cell_width * num_scaled_cells * y, buf, sizeof(buf[0]) * scaled_metrics.cell_width * num_scaled_cells);
    } else memset(buf, 0xff, sizeof(buf[0]) * num_glyphs * scaled_metrics.cell_height * scaled_metrics.cell_width);
}

static unsigned
inked_width(const pixel *canvas, unsigned width, unsigned height) {
    unsigned ans = 0;
    for (unsigned y = 0; y < height; y++, canvas += width) {
        for (unsigned x = width; x > ans; x--) {
            if (canvas[x - 1] & 0xff) {
                ans = x;
                break;
            }
        }
    }
    return ans;
}

static void
apply_horizontal_alignment(
    pixel *canvas,
    RunFont rf,
    bool center_glyph,
    GlyphRenderInfo ri,
    unsigned max_render_width,
    unsigned canvas_height,
    unsigned num_cells,
    unsigned num_glyphs,
    bool was_colored) {
    int delta = 0;
#ifdef __APPLE__
    if (num_cells == 2 && was_colored) center_glyph = true;
#else
    (void)was_colored;
#endif
    const bool align_subscaled = rf.subscale_n && rf.subscale_d && rf.align.horizontal && rf.subscale_n < rf.subscale_d;
    if (align_subscaled) {
        delta = max_render_width - ri.rendered_width;
        if (rf.align.horizontal == 2) delta /= 2;
    } else if (center_glyph && num_glyphs && num_cells > 1 && ri.rendered_width < max_render_width) {
        unsigned half = (max_render_width - ri.rendered_width) / 2;
        if (half > 1) delta = half;
    }
    delta -= ri.x;
    // Ink can extend past the advance of a glyph, do not shift it off the canvas
    if (align_subscaled && delta > 0) delta = MIN(delta, (int)(ri.canvas_width - inked_width(canvas, ri.canvas_width, canvas_height)));
    if (delta > 0) right_shift_canvas(canvas, ri.canvas_width, canvas_height, delta);
}


static inline __attribute__((always_inline)) void
render_group(
    FontGroup *fg,
    unsigned num_cells,
    unsigned num_glyphs,
    CPUCell *cpu_cells,
    GPUCell *gpu_cells,
    hb_glyph_info_t *info,
    hb_glyph_position_t *positions,
    RunFont rf,
    glyph_index *glyphs,
    unsigned glyph_count,
    bool center_glyph,
    const TextCache *tc,
    float scale,
    FontCellMetrics unscaled_metrics,
    bool rtl) {
#define sp global_glyph_render_scratch.sprite_positions
    const FontCellMetrics scaled_metrics = fg->fcm;
    const Font *font = fg->fonts + rf.font_idx;
    bool all_rendered = true;
    const bool rtl_group = rtl && num_cells > 1;

    unsigned num_scaled_cells = MAX(1u, (unsigned)ceil(num_cells / scale));
    const unsigned canvas_width = num_cells * unscaled_metrics.cell_width;
    const bool rendering_in_smaller_area = rf.subscale_n < rf.subscale_d;
    if (rendering_in_smaller_area) {
        // scw might be 1 px less than scaled_metrics.cell_width because of rounding, but it is the correct value
        // to use to determine the num of scaled cells
        unsigned scw = (unsigned)(unscaled_metrics.cell_width * scale);
        num_scaled_cells = num_cells * unscaled_metrics.cell_width / scw;
    }
    GlyphFill fill = {0};
    if (rendering_in_smaller_area) {
        // The width of a cell of the scaled font is fractional and the advances of its glyphs are rounded, so the
        // glyphs are spread out to exactly fill the cells of the scaled font that fit in the group.
        const float pitch = unscaled_metrics.cell_width * scale;
        fill.num_cells = (unsigned)floorf(canvas_width / pitch + 0.01f);
        fill.width = MIN(canvas_width, (unsigned)roundf(fill.num_cells * pitch));
    }
    unsigned scaled_canvas_width = num_scaled_cells * scaled_metrics.cell_width;

#define failed                                                                \
    {                                                                         \
        if (PyErr_Occurred()) PyErr_Print();                                  \
        for (unsigned i = 0; i < num_cells; i++) gpu_cells[i].sprite_idx = 0; \
        return;                                                               \
    }

    // One can have infinite ligatures with repeated groups of sprites when scaled size is an exact multiple or
    // divisor of unscaled size but I cant be bothered to implement that.
    const bool is_infinite_ligature = num_cells == num_scaled_cells && num_cells > 9 && num_glyphs == num_cells;
    for (unsigned i = 0, ligature_index = 0; i < num_cells; i++) {
        bool is_repeat_sprite =
            is_infinite_ligature && i > 1 && i + 1 < num_glyphs && glyphs[i] == glyphs[i - 1] && glyphs[i] == glyphs[i - 2] && glyphs[i] == glyphs[i + 1];
        sp[i] = is_repeat_sprite ? sp[i - 1] : sprite_position_for(fg, rf, glyphs, glyph_count, ligature_index++, num_cells, rtl_group);
        if (!sp[i]) failed;
        if (!sp[i]->rendered) all_rendered = false;
    }
#define cell_for_slice(i) (gpu_cells + (rtl_group ? num_cells - 1 - (i) : (i)))
    if (all_rendered) {
        for (unsigned i = 0; i < num_cells; i++) set_cell_sprite(cell_for_slice(i), sp[i]);
        return;
    }

    // Layout of the canvas, in pixels:
    // * [0, image_size): the image of the group, with one more row for the underline exclusion zone, which is read
    //   when a cell is sent to the GPU straight from the canvas. Glyphs are rendered here at a stride of
    //   scaled_canvas_width, unless they are rendered into scratch.
    // * [scratch_offset, scratch_offset + render_size): scratch, used when rendering into a smaller area with a
    //   different stride. Glyphs are rendered here and their rows copied to the start of the canvas, at a stride of
    //   canvas_width. It starts after the image, so that the copies do not overwrite rows not yet copied.
    // * The last sprite_size pixels: where cells are extracted to, see pointer_to_space_for_last_sprite(). They are
    //   after the image and scratch, as both are read while cells are extracted.
    const bool use_scratch = rendering_in_smaller_area && canvas_width != scaled_canvas_width;
    const size_t render_size = (size_t)scaled_canvas_width * scaled_metrics.cell_height;
    const size_t image_size = (size_t)MAX(canvas_width, scaled_canvas_width) * (MAX(unscaled_metrics.cell_height, scaled_metrics.cell_height) + 1);
    const size_t scratch_offset = use_scratch ? image_size : 0;
    const size_t sprite_size = sprite_size_with_exclusion_zone(unscaled_metrics);
    reserve_canvas(fg, MAX(num_cells, num_scaled_cells) + 1, rf.scale, sizeof(pixel) * (image_size + (use_scratch ? render_size : 0) + sprite_size));
    // Clear only what is read before being written: the area glyphs are rendered into, and without scratch the whole
    // image, as the underline exclusion zone row may be sent to the GPU. Rows copied from scratch overwrite the rows of
    // the image that are read when scratch is used and extracting a cell clears the space it is extracted to.
    if (use_scratch) memset(fg->canvas.buf + scratch_offset, 0, sizeof(pixel) * render_size);
    else memset(fg->canvas.buf, 0, sizeof(pixel) * image_size);
    pixel *canvas = fg->canvas.buf + scratch_offset;
    text_in_cell(cpu_cells, tc, global_glyph_render_scratch.lc);
    bool is_only_filled_boxes = false;
    if (global_glyph_render_scratch.lc->chars[0] == 0x2588) {
        glyph_index box_glyph_id = global_glyph_render_scratch.glyphs[0];
        is_only_filled_boxes = true;
        for (unsigned i = 1; i < num_glyphs && is_only_filled_boxes; i++)
            if (global_glyph_render_scratch.glyphs[i] != box_glyph_id) is_only_filled_boxes = false;
    }
    bool was_colored = !is_only_filled_boxes && has_emoji_presentation(cpu_cells, global_glyph_render_scratch.lc);
    GlyphRenderInfo ri = {0};
    if (is_only_filled_boxes) { // special case rendering of █ for tests
        render_filled_sprite(canvas, num_glyphs, scaled_metrics, num_scaled_cells);
        ri.canvas_width = canvas_width;
        ri.rendered_width = num_glyphs * scaled_metrics.cell_width;
        // dump_sprite(canvas, scaled_metrics.cell_width * num_scaled_cells, scaled_metrics.cell_height);
    } else {
        render_glyphs_in_cells(
            font->face,
            font->bold,
            font->italic,
            info,
            positions,
            num_glyphs,
            canvas,
            scaled_metrics.cell_width,
            scaled_metrics.cell_height,
            num_scaled_cells,
            scaled_metrics.baseline,
            &was_colored,
            (FONTS_DATA_HANDLE)fg,
            fill,
            &ri);
        ri.rendered_width = MIN(ri.rendered_width, ri.canvas_width);
    }
    // printf("num_cells: %u num_scaled_cells: %u num_glyphs: %u scale: %f unscaled: %ux%u scaled: %ux%u rendered_width: %d\n", num_cells, num_scaled_cells,
    // num_glyphs, scale, unscaled_metrics.cell_width, unscaled_metrics.cell_height, scaled_metrics.cell_width, scaled_metrics.cell_height, ri.rendered_width);
    if (use_scratch) {
        unsigned stride = MIN(canvas_width, scaled_canvas_width);
        for (unsigned y = 0; y < scaled_metrics.cell_height; y++) {
            pixel *dest_row = fg->canvas.buf + y * canvas_width;
            memcpy(dest_row, canvas + y * scaled_canvas_width, sizeof(pixel) * stride);
            if (scaled_canvas_width < canvas_width) memset(dest_row + scaled_canvas_width, 0, sizeof(pixel) * (canvas_width - scaled_canvas_width));
        }
        ri.canvas_width = canvas_width;
        scaled_canvas_width = canvas_width;
        canvas = fg->canvas.buf;
    }
    const bool subscaled = rf.subscale_n && rf.subscale_d;
    apply_horizontal_alignment(canvas, rf, center_glyph, ri, canvas_width, scaled_metrics.cell_height, num_scaled_cells, num_glyphs, was_colored);
    if (rtl_group && !subscaled && !center_glyph && !was_colored) {
        // A glyph narrower than its group (lam-alef in a monospace font) sits in the group's last cells, so that it
        // touches the letter it joins. Advances can be zero and ink narrower than the box, so use the larger of the two.
        // The shift never moves ink off the canvas.
        const unsigned inked = inked_width(canvas, ri.canvas_width, scaled_metrics.cell_height);
        const unsigned used = MIN(ri.canvas_width, MAX(inked, ri.rendered_width));
        const unsigned unused = MIN(ri.canvas_width - used + scaled_metrics.cell_width / 8, ri.canvas_width - 1);
        const unsigned delta = MIN((unused / scaled_metrics.cell_width) * scaled_metrics.cell_width, ri.canvas_width - inked);
        if (delta) right_shift_canvas(canvas, ri.canvas_width, scaled_metrics.cell_height, delta);
    }
    if (PyErr_Occurred()) PyErr_Print();
    // display_glyph(canvas, canvas_width, scaled_metrics.cell_height); printf("\n");

    fg->fcm = unscaled_metrics; // needed for current_send_sprite_to_gpu()

    if (num_cells == num_scaled_cells && scale == 1.f && !rendering_in_smaller_area) {
        Region src = {.bottom = unscaled_metrics.cell_height, .right = unscaled_metrics.cell_width}, dest = src;
        DecorationMetadata dm = index_for_decorations(fg, rf, src, dest, scaled_metrics);
        for (unsigned i = 0; i < num_cells; i++) {
            if (!sp[i]->rendered) {
                bool is_repeat_sprite = is_infinite_ligature && i > 0 && sp[i]->idx == sp[i - 1]->idx;
                if (!is_repeat_sprite) {
                    pixel *b = num_cells == 1 ? canvas : extract_cell_from_canvas(fg, i, num_cells);
                    sp[i]->idx = current_send_sprite_to_gpu(fg, b, dm, scaled_metrics);
                    if (!sp[i]->idx) failed;
                } else sp[i]->idx = sp[i - 1]->idx;
                sp[i]->rendered = true;
                sp[i]->colored = was_colored;
            }
            set_cell_sprite(cell_for_slice(i), sp[i]);
        }
    } else {
        Region src = {.bottom = scaled_metrics.cell_height, .right = scaled_metrics.cell_width * num_scaled_cells},
               dest = {.right = unscaled_metrics.cell_width};
        calculate_regions_for_line(rf, unscaled_metrics.cell_height, &src, &dest);
        DecorationMetadata dm = index_for_decorations(fg, rf, src, dest, scaled_metrics);
        if (rendering_in_smaller_area) src.right = unscaled_metrics.cell_width;
        // printf("line: %u src -> dest: (%u %u) -> (%u %u)\n", rf.multicell_y, src.top, src.bottom, dest.top, dest.bottom);
        for (unsigned i = 0; i < num_cells; i++) {
            if (!sp[i]->rendered) {
                pixel *b = extract_cell_region(&fg->canvas, i, &src, &dest, scaled_canvas_width, unscaled_metrics);
                /*printf("cell %u src -> dest: (%u %u) -> (%u %u)\n", i, src.left, src.right, dest.left, dest.right);*/
                sp[i]->idx = current_send_sprite_to_gpu(fg, b, dm, scaled_metrics);
                if (!sp[i]->idx) failed;
                /*dump_sprite(b, unscaled_metrics.cell_width, unscaled_metrics.cell_height);*/
                sp[i]->rendered = true;
                sp[i]->colored = was_colored;
            }
            set_cell_sprite(cell_for_slice(i), sp[i]);
        }
    }
    fg->fcm = scaled_metrics;
#undef cell_for_slice
#undef sp
#undef failed
}

typedef ShapeGroup Group;

typedef struct {
    // The codepoints [shaped_start, shaped_end) belong to the clusters of the
    // glyphs grouped so far, which completed num_shaped_cells cells, see
    // consume_cells_of_cluster()
    uint32_t shaped_start, shaped_end, num_shaped_cells;
    bool prev_was_special, prev_was_empty;
    Group *groups;
    size_t groups_capacity, group_idx, glyph_idx, cell_idx, num_cells, num_glyphs;
    CPUCell *first_cpu_cell;
    GPUCell *first_gpu_cell;
    hb_glyph_info_t *info, *info_storage;
    hb_glyph_position_t *positions, *pos_storage;
    size_t glyph_capacity;
} GroupState;

static GroupState group_state = {0};

static bool
ensure_group_glyph_storage(size_t n) {
    if (group_state.glyph_capacity >= n) return true;
    size_t cap = MAX(n, group_state.glyph_capacity * 2);
    if (!cap) cap = 64;
    hb_glyph_info_t *info = realloc(group_state.info_storage, cap * sizeof(*info));
    if (!info) return false;
    group_state.info_storage = info;
    hb_glyph_position_t *pos = realloc(group_state.pos_storage, cap * sizeof(*pos));
    if (!pos) return false;
    group_state.pos_storage = pos;
    group_state.glyph_capacity = cap;
    return true;
}

static bool
ensure_group_capacity(size_t num_cells, size_t num_groups) {
    size_t needed = MAX(num_groups, 2 * num_cells);
    if (group_state.groups_capacity >= needed && group_state.groups) return true;
    size_t cap = MAX(128u, needed);
    Group *groups = realloc(group_state.groups, sizeof(Group) * cap);
    if (!groups) return false;
    group_state.groups = groups;
    group_state.groups_capacity = cap;
    return true;
}

static bool
restore_shaped_run(CPUCell *first_cpu_cell, GPUCell *first_gpu_cell, index_type num_cells, const ShapedRun *cached) {
    if (!ensure_group_capacity(num_cells, cached->num_groups)) return false;
    // every group up to group_idx is overwritten below and nothing reads past it, so zeroing the whole array is unnecessary
    if (cached->num_groups) memcpy(group_state.groups, cached->groups, cached->num_groups * sizeof(Group));
    else zero_at_ptr(group_state.groups);
    if (cached->num_glyphs) {
        if (!ensure_group_glyph_storage(cached->num_glyphs)) return false;
        memcpy(group_state.info_storage, cached->info, cached->num_glyphs * sizeof(cached->info[0]));
        memcpy(group_state.pos_storage, cached->positions, cached->num_glyphs * sizeof(cached->positions[0]));
        group_state.info = group_state.info_storage;
        group_state.positions = group_state.pos_storage;
    } else {
        group_state.info = NULL;
        group_state.positions = NULL;
    }
    group_state.num_glyphs = cached->num_glyphs;
    group_state.num_cells = num_cells;
    group_state.group_idx = cached->num_groups ? cached->num_groups - 1 : 0;
    group_state.glyph_idx = 0;
    group_state.cell_idx = 0;
    group_state.first_cpu_cell = first_cpu_cell;
    group_state.first_gpu_cell = first_gpu_cell;
    return true;
}

static void
shape(
    CPUCell *first_cpu_cell,
    GPUCell *first_gpu_cell,
    index_type num_cells,
    hb_font_t *font,
    Font *fobj,
    bool disable_ligature,
    const TextCache *tc,
    ShapeDirection dir) {
    if (!ensure_group_capacity(num_cells, 0)) fatal("Out of memory");
    RAII_ListOfChars(lc);
    group_state.shaped_start = UINT32_MAX;
    group_state.shaped_end = 0;
    group_state.num_shaped_cells = 0;
    group_state.prev_was_special = false;
    group_state.prev_was_empty = false;
    zero_at_ptr_count(group_state.groups, group_state.groups_capacity);
    group_state.group_idx = 0;
    group_state.glyph_idx = 0;
    group_state.cell_idx = 0;
    group_state.num_cells = num_cells;
    group_state.first_cpu_cell = first_cpu_cell;
    group_state.first_gpu_cell = first_gpu_cell;
    load_hb_buffer(first_cpu_cell, num_cells, tc, &lc);
    if (dir != DIRECTION_GUESS) hb_buffer_set_direction(harfbuzz_buffer, dir == DIRECTION_RTL ? HB_DIRECTION_RTL : HB_DIRECTION_LTR);

    size_t num_features = fobj->num_ffs_hb_features;
    if (num_features && !disable_ligature) num_features--; // the last feature is always -calt
    hb_shape(font, harfbuzz_buffer, fobj->ffs_hb_features, num_features);
    // Cells are stored in logical order and the upload reorders them, so each group must land on its logical cells.
    // The guessed path keeps HarfBuzz's visual order.
    if (dir == DIRECTION_RTL) hb_buffer_reverse_clusters(harfbuzz_buffer);

    unsigned int info_length, positions_length;
    group_state.info = hb_buffer_get_glyph_infos(harfbuzz_buffer, &info_length);
    group_state.positions = hb_buffer_get_glyph_positions(harfbuzz_buffer, &positions_length);
    if (!group_state.info || !group_state.positions) group_state.num_glyphs = 0;
    else group_state.num_glyphs = MIN(info_length, positions_length);
}

static char_type
codepoint_for_cluster(uint32_t cluster) {
    // The first codepoint of the cluster, which is its offset into the shaped text
    if (cluster >= shape_buffer.num_codepoints) return 0;
    char_type cc = shape_buffer.codepoints[cluster];
    // VS15/16 cause rendering to break, as they get marked as
    // special glyphs, so map to 0, to avoid that
    return (cc == VS15 || cc == VS16) ? 0 : cc;
}

static bool
is_special_glyph(glyph_index glyph_id, Font *font, uint32_t cluster) {
    // A glyph is special if the codepoint it corresponds to matches a
    // different glyph in the font
    GlyphProperties s = find_glyph_properties(font->glyph_properties_hash_table, glyph_id);
    if (!s.special_set) {
        const char_type codepoint = codepoint_for_cluster(cluster);
        bool is_special = codepoint ? (glyph_id != glyph_id_for_codepoint(font->face, codepoint) ? true : false) : false;
        s.special_set = 1;
        s.special_val = is_special;
        set_glyph_properties(font->glyph_properties_hash_table, glyph_id, s);
    }
    return s.special_val;
}

static bool
is_empty_glyph(glyph_index glyph_id, Font *font) {
    // A glyph is empty if its metrics have a width of zero
    GlyphProperties s = find_glyph_properties(font->glyph_properties_hash_table, glyph_id);
    if (!s.empty_set) {
        s.empty_val = is_glyph_empty(font->face, glyph_id) ? 1 : 0;
        s.empty_set = 1;
        set_glyph_properties(font->glyph_properties_hash_table, glyph_id, s);
    }
    return s.empty_val;
}

static LigatureType
ligature_type_from_glyph_name(const char *glyph_name, SpacerStrategy strategy) {
    const char *p, *m, *s, *e;
    if (strategy == SPACERS_IOSEVKA) {
        p = strrchr(glyph_name, '.');
        m = ".join-m";
        s = ".join-l";
        e = ".join-r";
    } else {
        p = strrchr(glyph_name, '_');
        m = "_middle.seq";
        s = "_start.seq";
        e = "_end.seq";
    }
    if (p) {
        if (strcmp(p, m) == 0) return INFINITE_LIGATURE_MIDDLE;
        if (strcmp(p, s) == 0) return INFINITE_LIGATURE_START;
        if (strcmp(p, e) == 0) return INFINITE_LIGATURE_END;
    }
    return LIGATURE_UNKNOWN;
}

#define G(x) (group_state.x)

static unsigned int
consume_cells_of_cluster(uint32_t cluster, uint32_t next_cluster) {
    // Called for the last glyph of a cluster, that is, when next_cluster is
    // different from cluster, returns the number of cells completed by the
    // cluster and advances the cell cursor past them.
    //
    // Clusters are the offset of their first codepoint in the shaped text and
    // a cluster covers the codepoints up to the nearest larger cluster. They
    // increase in a forward (LTR) buffer and decrease in a backward (RTL) one,
    // where HarfBuzz returns glyphs in visual order. So the clusters seen so
    // far always cover a prefix of the text, or a suffix of it, and a cell is
    // completed once all its codepoints are covered, which in a backward buffer
    // happens with the cluster holding its first codepoint, not its last.
    const uint32_t n = shape_buffer.num_codepoints;
    if (cluster >= n) return 0; // cannot happen
    // In a backward buffer only the first cluster can be the end of the text,
    // so next_cluster is only needed for forward buffers
    const uint32_t end = next_cluster > cluster ? next_cluster : n;
    G(shaped_start) = MIN(G(shaped_start), cluster);
    G(shaped_end) = MIN(n, MAX(G(shaped_end), end));
    // cells inside [shaped_start, shaped_end) are those not starting before it
    // and not ending after it, as the range is a prefix or suffix of the text
    const uint32_t ending_by = shape_buffer.cells_at[G(shaped_end)].ending_by;
    const uint32_t starting_before = shape_buffer.cells_at[G(shaped_start)].starting_before;
    const uint32_t num_shaped_cells = ending_by > starting_before ? ending_by - starting_before : 0;
    unsigned int num = num_shaped_cells > G(num_shaped_cells) ? num_shaped_cells - G(num_shaped_cells) : 0;
    G(num_shaped_cells) = MAX(G(num_shaped_cells), num_shaped_cells);
    num = MIN(num, G(num_cells) - G(cell_idx));
    G(cell_idx) += num;
    return num;
}

static bool
shaped_glyphs_have_iosevka_join_names(hb_font_t *hbf) {
    char glyph_name[256];
    glyph_name[arraysz(glyph_name) - 1] = 0;
    for (unsigned i = 0; i < G(num_glyphs); i++) {
        glyph_index glyph_id = G(info)[i].codepoint;
        hb_font_glyph_to_string(hbf, glyph_id, glyph_name, arraysz(glyph_name) - 1);
        // check if glyph name endswith .join-(l|r|m)
        char *dot = strrchr(glyph_name, '.');
        if (dot && strlen(dot + 1) == 6 && memcmp(dot + 1, "join-", sizeof("join-") - 1) == 0 && (dot[6] == 'l' || dot[6] == 'r' || dot[6] == 'm')) return true;
    }
    return false;
}

static size_t
set_ascii_cells(CPUCell *cpu_cells, const char *text) {
    size_t i;
    for (i = 0; text[i] != 0; i++) cell_set_char(cpu_cells + i, text[i]);
    return i;
}

static void
detect_spacer_strategy(hb_font_t *hbf, Font *font, const TextCache *tc) {
    CPUCell cpu_cells[5] = {0};
    size_t len = set_ascii_cells(cpu_cells, "===");
    const CellAttrs w1 = {0};
    GPUCell gpu_cells[5] = {{.attrs = w1}, {.attrs = w1}, {.attrs = w1}, {.attrs = w1}, {.attrs = w1}};
    shape(cpu_cells, gpu_cells, len, hbf, font, false, tc, DIRECTION_GUESS);
    font->spacer_strategy = SPACERS_BEFORE;
    if (G(num_glyphs) > 1) {
        glyph_index glyph_id = G(info)[G(num_glyphs) - 1].codepoint;
        bool is_special = is_special_glyph(glyph_id, font, G(info)[G(num_glyphs) - 1].cluster);
        bool is_empty = is_special && is_empty_glyph(glyph_id, font);
        if (is_empty) font->spacer_strategy = SPACERS_AFTER;
    }
    static const char *probes[5] = {"==", "->", "<-", "<<=", "<==>"};
    for (size_t i = 0; i < arraysz(probes); i++) {
        len = set_ascii_cells(cpu_cells, probes[i]);
        shape(cpu_cells, gpu_cells, len, hbf, font, false, tc, DIRECTION_GUESS);
        if (shaped_glyphs_have_iosevka_join_names(hbf)) {
            font->spacer_strategy = SPACERS_IOSEVKA;
            break;
        }
    }
    // If spacer_strategy is still default, check ### glyph to confirm strategy
    // https://github.com/kovidgoyal/kitty/issues/4721
    if (font->spacer_strategy == SPACERS_BEFORE) {
        len = set_ascii_cells(cpu_cells, "###");
        shape(cpu_cells, gpu_cells, len, hbf, font, false, tc, DIRECTION_GUESS);
        if (G(num_glyphs) > 1) {
            glyph_index glyph_id = G(info)[G(num_glyphs) - 1].codepoint;
            bool is_special = is_special_glyph(glyph_id, font, G(info)[G(num_glyphs) - 1].cluster);
            bool is_empty = is_special && is_empty_glyph(glyph_id, font);
            if (is_empty) font->spacer_strategy = SPACERS_AFTER;
        }
    }
}

static LigatureType
ligature_type_for_glyph(hb_font_t *hbf, glyph_index glyph_id, SpacerStrategy strategy) {
    static char glyph_name[128];
    glyph_name[arraysz(glyph_name) - 1] = 0;
    hb_font_glyph_to_string(hbf, glyph_id, glyph_name, arraysz(glyph_name) - 1);
    return ligature_type_from_glyph_name(glyph_name, strategy);
}

#define L INFINITE_LIGATURE_START
#define M INFINITE_LIGATURE_MIDDLE
#define R INFINITE_LIGATURE_END
#define I LIGATURE_UNKNOWN
static bool
is_iosevka_lig_starter(LigatureType before, LigatureType current, LigatureType after) {
    return (current == R || (current == I && (after == L || after == M))) && !(before == R || before == M);
}

static bool
is_iosevka_lig_ender(LigatureType before, LigatureType current, LigatureType after) {
    return (current == L || (current == I && (before == R || before == M))) && !(after == L || after == M);
}
#undef L
#undef M
#undef R
#undef I

static LigatureType *ligature_types = NULL;
static size_t ligature_types_sz = 0;

static void
group_iosevka(Font *font, hb_font_t *hbf) {
    // Group as per algorithm discussed in: https://github.com/be5invis/Iosevka/issues/1007
    if (ligature_types_sz <= G(num_glyphs)) {
        ligature_types_sz = G(num_glyphs) + 16;
        ligature_types = realloc(ligature_types, ligature_types_sz * sizeof(ligature_types[0]));
        if (!ligature_types) fatal("Out of memory allocating ligature types array");
    }
    for (size_t i = G(glyph_idx); i < G(num_glyphs); i++) { ligature_types[i] = ligature_type_for_glyph(hbf, G(info)[i].codepoint, font->spacer_strategy); }

    uint32_t cluster, next_cluster;
    while (G(glyph_idx) < G(num_glyphs) && G(cell_idx) < G(num_cells)) {
        cluster = G(info)[G(glyph_idx)].cluster;
        bool is_last_glyph = G(glyph_idx) == G(num_glyphs) - 1;
        Group *current_group = G(groups) + G(group_idx);
        next_cluster = is_last_glyph ? cluster : G(info)[G(glyph_idx) + 1].cluster;
        const LigatureType before = G(glyph_idx) ? ligature_types[G(glyph_idx - 1)] : LIGATURE_UNKNOWN;
        const LigatureType current = ligature_types[G(glyph_idx)];
        const LigatureType after = is_last_glyph ? LIGATURE_UNKNOWN : ligature_types[G(glyph_idx + 1)];
        bool end_current_group = false;
        if (current_group->num_glyphs) {
            if (is_iosevka_lig_ender(before, current, after)) end_current_group = true;
            else {
                if (!current_group->num_cells && !current_group->has_special_glyph) {
                    if (is_iosevka_lig_starter(before, current, after)) current_group->has_special_glyph = true;
                    else end_current_group = true;
                }
            }
        }
        if (!current_group->num_glyphs++) {
            if (is_iosevka_lig_starter(before, current, after)) current_group->has_special_glyph = true;
            else end_current_group = true;
            current_group->first_glyph_idx = G(glyph_idx);
            current_group->first_cell_idx = G(cell_idx);
        }
        if (is_last_glyph) {
            // soak up all remaining cells
            if (G(cell_idx) < G(num_cells)) {
                unsigned int num_left = G(num_cells) - G(cell_idx);
                current_group->num_cells += num_left;
                G(cell_idx) += num_left;
            }
        } else if (next_cluster != cluster) current_group->num_cells += consume_cells_of_cluster(cluster, next_cluster);
        if (end_current_group && current_group->num_cells) G(group_idx)++;
        G(glyph_idx)++;
    }
}

static void
group_normal(Font *font, hb_font_t *hbf) {
    /* Now distribute the glyphs into groups of cells
     * Considerations to keep in mind:
     * Group sizes should be as small as possible for best performance
     * Combining chars can result in multiple glyphs rendered into a single cell
     * Emoji and East Asian wide chars can cause a single glyph to be rendered over multiple cells
     * Ligature fonts, take two common approaches:
     * 1. ABC becomes EMPTY, EMPTY, WIDE GLYPH this means we have to render N glyphs in N cells (example Fira Code)
     * 2. ABC becomes WIDE GLYPH this means we have to render one glyph in N cells (example Operator Mono Lig)
     * 3. ABC becomes WIDE GLYPH, EMPTY, EMPTY this means we have to render N glyphs in N cells (example Cascadia Code)
     * 4. Variable length ligatures are identified by a glyph naming convention of _start.seq, _middle.seq and _end.seq
     *    with EMPTY glyphs in the middle or after (both Fira Code and Cascadia Code)
     *
     * We rely on the cluster numbers from harfbuzz to tell us how many unicode codepoints a glyph corresponds to.
     * Then we check if the glyph is a ligature glyph (is_special_glyph) and if it is an empty glyph.
     * We detect if the font uses EMPTY glyphs before or after ligature glyphs (1. or 3. above) by checking what it does for === and ###.
     * Finally we look at the glyph name. These five datapoints give us enough information to satisfy the constraint above,
     * for a wide variety of fonts.
     */
    uint32_t cluster, next_cluster;
    bool add_to_current_group;
    bool prev_glyph_was_inifinte_ligature_end = false;
    while (G(glyph_idx) < G(num_glyphs) && G(cell_idx) < G(num_cells)) {
        glyph_index glyph_id = G(info)[G(glyph_idx)].codepoint;
        LigatureType ligature_type = ligature_type_for_glyph(hbf, glyph_id, font->spacer_strategy);
        cluster = G(info)[G(glyph_idx)].cluster;
        bool is_special = is_special_glyph(glyph_id, font, cluster);
        bool is_empty = is_special && is_empty_glyph(glyph_id, font);
        bool is_last_glyph = G(glyph_idx) == G(num_glyphs) - 1;
        Group *current_group = G(groups) + G(group_idx);
        next_cluster = is_last_glyph ? cluster : G(info)[G(glyph_idx) + 1].cluster;
        if (!current_group->num_glyphs) {
            add_to_current_group = true;
        } else if (current_group->started_with_infinite_ligature) {
            if (prev_glyph_was_inifinte_ligature_end) add_to_current_group = is_empty && font->spacer_strategy == SPACERS_AFTER;
            else add_to_current_group = ligature_type == INFINITE_LIGATURE_MIDDLE || ligature_type == INFINITE_LIGATURE_END || is_empty;
        } else {
            if (is_special) {
                if (!current_group->num_cells) add_to_current_group = true;
                else if (font->spacer_strategy == SPACERS_BEFORE) add_to_current_group = G(prev_was_empty);
                else add_to_current_group = is_empty;
            } else {
                add_to_current_group = !G(prev_was_special) || !current_group->num_cells;
            }
        }
#if 0
        char ch[8] = {0};
        encode_utf8(codepoint_for_cluster(cluster), ch);
        printf("\x1b[32m→ %s\x1b[m glyph_idx: %zu glyph_id: %u group_idx: %zu cluster: %u -> %u is_special: %d\n"
                "  current_group: (%u cells, %u glyphs) add_to_current_group: %d\n",
                ch, G(glyph_idx), glyph_id, G(group_idx), cluster, next_cluster, is_special,
                current_group->num_cells, current_group->num_glyphs, add_to_current_group);
#endif

        if (!add_to_current_group) { current_group = G(groups) + ++G(group_idx); }
        if (!current_group->num_glyphs++) {
            if (ligature_type == INFINITE_LIGATURE_START || ligature_type == INFINITE_LIGATURE_MIDDLE) current_group->started_with_infinite_ligature = true;
            current_group->first_glyph_idx = G(glyph_idx);
            current_group->first_cell_idx = G(cell_idx);
        }

        if (is_special) current_group->has_special_glyph = true;
        if (is_last_glyph) {
            // soak up all remaining cells
            if (G(cell_idx) < G(num_cells)) {
                unsigned int num_left = G(num_cells) - G(cell_idx);
                current_group->num_cells += num_left;
                G(cell_idx) += num_left;
            }
        } else if (next_cluster != cluster) {
            unsigned int num_cells_consumed = consume_cells_of_cluster(cluster, next_cluster);
            if (num_cells_consumed) {
                current_group->num_cells += num_cells_consumed;
                if (!is_special) { // not a ligature, end the group
                    G(group_idx)++;
                    current_group = G(groups) + G(group_idx);
                }
            }
        }

        G(prev_was_special) = is_special;
        G(prev_was_empty) = is_empty;
        prev_glyph_was_inifinte_ligature_end = ligature_type == INFINITE_LIGATURE_END;
        G(glyph_idx)++;
    }
}

// In logical order a mark written after a ligature that ends inside the mark's cell (lam-alef and a mark on the alef)
// follows the ligature's glyph, which completes only its earlier cells, so the grouping gives the mark's cell to a group
// starting with the mark. A group starting inside a cell joins the one before it, which holds the cell's first
// codepoints, as the mark joins the ligature's group in visual order.
static void
join_groups_starting_inside_a_cell(void) {
    unsigned last = 0;
    for (unsigned idx = 1; idx <= G(group_idx); idx++) {
        const Group *group = G(groups) + idx;
        const uint32_t cluster = group->num_glyphs ? G(info)[group->first_glyph_idx].cluster : 0;
        if (shape_buffer.cells_at[cluster].starting_before > shape_buffer.cells_at[cluster].ending_by) {
            Group *prev = G(groups) + last;
            prev->num_glyphs += group->num_glyphs;
            prev->num_cells += group->num_cells;
            prev->has_special_glyph |= group->has_special_glyph;
        } else if (++last != idx) G(groups)[last] = *group;
    }
    G(group_idx) = last;
}

static float
shape_run(
    CPUCell *first_cpu_cell,
    GPUCell *first_gpu_cell,
    index_type num_cells,
    Font *font,
    RunFont rf,
    FontGroup *fg,
    bool disable_ligature,
    const TextCache *tc,
    ShapeDirection dir) {
    float scale = apply_scale_to_font_group(fg, &rf);
    const uint8_t key_scale = (uint8_t)MAX(1u, rf.scale);
    uint8_t subscale = ((rf.subscale_n & 0xf) << 4) | (rf.subscale_d & 0xf);
    const uint8_t key_direction = (dir == DIRECTION_GUESS && OPT(force_ltr)) ? DIRECTION_LTR : dir;
    ShapedRun cached;
    if (shaped_run_get(font->shaped_run_hash_table, first_cpu_cell, num_cells, tc, disable_ligature, key_direction, key_scale, subscale, &cached)) {
        if (restore_shaped_run(first_cpu_cell, first_gpu_cell, num_cells, &cached)) {
            if (scale != 1.f) apply_scale_to_font_group(fg, NULL);
            return scale;
        }
    }
    if (scale != 1.f)
        if (!face_apply_scaling(font->face, (FONTS_DATA_HANDLE)fg) && PyErr_Occurred()) PyErr_Print();
    hb_font_t *hbf = harfbuzz_font_for_face(font->face);
    if (font->spacer_strategy == SPACER_STRATEGY_UNKNOWN) detect_spacer_strategy(hbf, font, tc);
    shape(first_cpu_cell, first_gpu_cell, num_cells, hbf, font, disable_ligature, tc, dir);
    if (font->spacer_strategy == SPACERS_IOSEVKA) group_iosevka(font, hbf);
    else group_normal(font, hbf);
    if (dir == DIRECTION_RTL) join_groups_starting_inside_a_cell();
#if 0
        static char dbuf[1024];
        // You can also generate this easily using hb-shape --show-extents --cluster-level=1 --shapers=ot /path/to/font/file text
        hb_buffer_serialize_glyphs(harfbuzz_buffer, 0, group_state.num_glyphs, dbuf, sizeof(dbuf), NULL, harfbuzz_font_for_face(font->face), HB_BUFFER_SERIALIZE_FORMAT_TEXT, HB_BUFFER_SERIALIZE_FLAG_DEFAULT | HB_BUFFER_SERIALIZE_FLAG_GLYPH_EXTENTS);
        printf("\n%s\n", dbuf);
#endif
    shaped_run_put(font->shaped_run_hash_table, G(info), G(positions), (unsigned)G(num_glyphs), G(groups), (unsigned)(G(group_idx) + 1));
    if (scale != 1.f) {
        apply_scale_to_font_group(fg, NULL);
        if (!face_apply_scaling(font->face, (FONTS_DATA_HANDLE)fg) && PyErr_Occurred()) PyErr_Print();
    }
    return scale;
}

static void
collapse_pua_space_ligature(index_type num_cells) {
    Group *g = G(groups);
    G(group_idx) = 0;
    g->num_cells = num_cells;
    // We dont want to render the spaces in a space ligature because
    // there exist stupid fonts like Powerline that have no space glyph,
    // so special case it: https://github.com/kovidgoyal/kitty/issues/1225
    g->num_glyphs = 1;
}

static bool
group_has_more_than_one_scaled_cell(const Group *group, float scale) {
    return group->num_cells / scale > 1.0f;
}


static void
split_run_at_offset(index_type cursor_offset, index_type *left, index_type *right, float scale) {
    *left = 0;
    *right = 0;
    for (unsigned idx = 0; idx < G(group_idx) + 1; idx++) {
        Group *group = G(groups) + idx;
        if (group->first_cell_idx <= cursor_offset && cursor_offset < group->first_cell_idx + group->num_cells) {
            if (group->has_special_glyph && group_has_more_than_one_scaled_cell(group, scale)) {
                // likely a calt ligature
                *left = group->first_cell_idx;
                *right = group->first_cell_idx + group->num_cells;
            }
            break;
        }
    }
}

static inline __attribute__((always_inline)) void
render_groups_(FontGroup *fg, RunFont rf, bool center_glyph, const TextCache *tc, const bool rtl) {
    unsigned idx = 0;
    const FontCellMetrics unscaled_metrics = fg->fcm;
    float scale = apply_scale_to_font_group(fg, &rf);
    if (scale != 1.f)
        if (!face_apply_scaling(fg->fonts[rf.font_idx].face, (FONTS_DATA_HANDLE)fg) && PyErr_Occurred()) PyErr_Print();
    while (idx <= G(group_idx)) {
        Group *group = G(groups) + idx;
        if (!group->num_cells) break;
        // printf("Group: idx: %u num_cells: %u num_glyphs: %u first_glyph_idx: %u first_cell_idx: %u total_num_glyphs: %zu\n", idx, group->num_cells,
        // group->num_glyphs, group->first_glyph_idx, group->first_cell_idx, group_state.num_glyphs);
        if (group->num_glyphs) {
            ensure_glyph_render_scratch_space(MAX(group->num_glyphs, group->num_cells));
            hb_glyph_info_t *info = G(info) + group->first_glyph_idx;
            hb_glyph_position_t *positions = G(positions) + group->first_glyph_idx;
            if (rtl && group->num_glyphs > 1) {
                copy_rtl_glyphs_in_visual_order(info, positions, group->num_glyphs);
                info = global_glyph_render_scratch.info;
                positions = global_glyph_render_scratch.positions;
            } else {
                // Left to right groups and groups of one glyph are in visual order already
                for (unsigned i = 0; i < group->num_glyphs; i++) global_glyph_render_scratch.glyphs[i] = info[i].codepoint;
            }
            render_group(
                fg,
                group->num_cells,
                group->num_glyphs,
                G(first_cpu_cell) + group->first_cell_idx,
                G(first_gpu_cell) + group->first_cell_idx,
                info,
                positions,
                rf,
                global_glyph_render_scratch.glyphs,
                group->num_glyphs,
                center_glyph,
                tc,
                scale,
                unscaled_metrics,
                rtl);
        }
        idx++;
    }
    if (scale != 1.f) {
        apply_scale_to_font_group(fg, NULL);
        if (!face_apply_scaling(fg->fonts[rf.font_idx].face, (FONTS_DATA_HANDLE)fg) && PyErr_Occurred()) PyErr_Print();
    }
}

// The group loop has one copy for each direction
static void
render_groups_ltr(FontGroup *fg, RunFont rf, bool center_glyph, const TextCache *tc) {
    render_groups_(fg, rf, center_glyph, tc, false);
}

static void
render_groups_rtl(FontGroup *fg, RunFont rf, bool center_glyph, const TextCache *tc) {
    render_groups_(fg, rf, center_glyph, tc, true);
}

// A call with a constant direction goes straight to its copy of the group loop
static inline __attribute__((always_inline)) void
render_groups(FontGroup *fg, RunFont rf, bool center_glyph, const TextCache *tc, bool rtl) {
    if (rtl) render_groups_rtl(fg, rf, center_glyph, tc);
    else render_groups_ltr(fg, rf, center_glyph, tc);
}

static PyObject *
shaped_groups_as_python(void) {
    PyObject *ans = PyList_New(0);
    if (!ans) return NULL;
    unsigned int idx = 0;
    while (idx <= G(group_idx)) {
        Group *group = G(groups) + idx;
        if (!group->num_cells) break;
        glyph_index first_glyph = group->num_glyphs ? G(info)[group->first_glyph_idx].codepoint : 0;
        PyObject *eg = PyTuple_New(group->num_glyphs);
        if (!eg) {
            Py_DECREF(ans);
            return NULL;
        }
        for (size_t g = 0; g < group->num_glyphs; g++) {
            PyObject *gid = Py_BuildValue("H", G(info)[group->first_glyph_idx + g].codepoint);
            if (!gid) {
                Py_DECREF(eg);
                Py_DECREF(ans);
                return NULL;
            }
            PyTuple_SET_ITEM(eg, g, gid);
        }
        PyObject *item = Py_BuildValue("IIHN", group->num_cells, group->num_glyphs, first_glyph, eg);
        if (!item) {
            Py_DECREF(ans);
            return NULL;
        }
        if (PyList_Append(ans, item) != 0) {
            Py_DECREF(item);
            Py_DECREF(ans);
            return NULL;
        }
        Py_DECREF(item);
        idx++;
    }
    return ans;
}

static struct {
    GPUCell *cells;
    index_type capacity;
} render_scratch = {0};

static GPUCell *
expanded_line_for_render(const Line *line) {
    // Rendering uses the style of cells and stores sprites in GPUCells, so
    // render into a scratch line of GPUCells built from the line.
    if (render_scratch.capacity < line->xnum) {
        GPUCell *n = realloc(render_scratch.cells, line->xnum * sizeof(GPUCell));
        if (!n) fatal("Out of memory allocating render scratch space");
        render_scratch.cells = n;
        render_scratch.capacity = line->xnum;
    }
    // Only the attributes (for font selection) and sprites are used when rendering
    const CellStyleTable *t = line_style_table(line);
    for (index_type i = 0; i < line->xnum; i++) {
        render_scratch.cells[i] = (GPUCell){
            .attrs = style_table_get(t, line->cpu_cells[i].style_idx)->attrs, .sprite_idx = line->render_cells ? line->render_cells[i].sprite_idx : 0};
    }
    return render_scratch.cells;
}

static PyObject *
test_shape(PyObject UNUSED *self, PyObject *args) {
    Line *line;
    char *path = NULL;
    int index = 0, rtl = 0;
    if (!PyArg_ParseTuple(args, "O!|zip", &Line_Type, &line, &path, &index, &rtl)) return NULL;
    if (!line_styles_are_valid(line)) return NULL;
    index_type num = 0;
    const CPUCell *c;
    while (num < line->xnum && cell_has_text(line->cpu_cells + num)) {
        index_type width = 1;
        if ((c = line->cpu_cells + num)->is_multicell) { width = mcd_x_limit(c) - c->x; }
        // a multicell char can be cut off by the end of the line
        num = MIN(num + width, line->xnum);
    }
    PyObject *face = NULL;
    Font *font;
    if (!num_font_groups) {
        PyErr_SetString(PyExc_RuntimeError, "must create at least one font group first");
        return NULL;
    }
    FontGroup *fg = font_groups;
    if (path) {
        face = face_from_path(path, index, (FONTS_DATA_HANDLE)font_groups);
        if (face == NULL) return NULL;
        font = calloc(1, sizeof(Font));
        if (!font) {
            Py_CLEAR(face);
            return PyErr_NoMemory();
        }
        font->face = face;
        if (!init_hash_tables(font)) {
            Py_CLEAR(face);
            free_maps(font);
            free(font);
            return NULL;
        }
    } else {
        font = fg->fonts + fg->medium_font_idx;
    }
    RunFont rf = {0};
    GPUCell *gpu_cells = expanded_line_for_render(line);
    shape_run(line->cpu_cells, gpu_cells, num, font, rf, fg, rtl, line->text_cache, rtl ? DIRECTION_RTL : DIRECTION_GUESS);
    PyObject *ans = shaped_groups_as_python();
    if (!ans) goto done;
    shape_run(line->cpu_cells, gpu_cells, num, font, rf, fg, rtl, line->text_cache, rtl ? DIRECTION_RTL : DIRECTION_GUESS);
    PyObject *cached = shaped_groups_as_python();
    if (!cached) {
        Py_CLEAR(ans);
        goto done;
    }
    int same = PyObject_RichCompareBool(ans, cached, Py_EQ);
    Py_DECREF(cached);
    if (same != 1) {
        Py_CLEAR(ans);
        if (same == 0) PyErr_SetString(PyExc_RuntimeError, "shaped run cache returned a different result than HarfBuzz");
    }
done:
    if (face) {
        Py_CLEAR(face);
        free_maps(font);
        free(font);
    }
    return ans;
}
#undef G

static inline __attribute__((always_inline)) void
render_shaped_run(
    FontGroup *fg,
    CPUCell *first_cpu_cell,
    GPUCell *first_gpu_cell,
    index_type num_cells,
    RunFont rf,
    bool pua_space_ligature,
    bool center_glyph,
    int cursor_offset,
    DisableLigature disable_ligature_strategy,
    const TextCache *tc,
    const ShapeDirection dir) {
    const bool rtl = dir == DIRECTION_RTL;
    // Contextual alternates are not applied to right-to-left runs: there operators such as => ligate into another
    // operator (≤), and reshaping part of a run at the cursor would break Arabic joining. So the cursor has nothing to split
    float scale = shape_run(
        first_cpu_cell, first_gpu_cell, num_cells, &fg->fonts[rf.font_idx], rf, fg, disable_ligature_strategy == DISABLE_LIGATURES_ALWAYS || rtl, tc, dir);
    if (pua_space_ligature) collapse_pua_space_ligature(num_cells);
    else if (cursor_offset > -1 && !rtl) { // false if DISABLE_LIGATURES_NEVER
        index_type left, right;
        split_run_at_offset(cursor_offset, &left, &right, scale);
        if (right > left) {
            if (left) {
                shape_run(first_cpu_cell, first_gpu_cell, left, &fg->fonts[rf.font_idx], rf, fg, false, tc, dir);
                render_groups(fg, rf, center_glyph, tc, rtl);
            }
            shape_run(first_cpu_cell + left, first_gpu_cell + left, right - left, &fg->fonts[rf.font_idx], rf, fg, true, tc, dir);
            render_groups(fg, rf, center_glyph, tc, rtl);
            if (right < num_cells) {
                shape_run(first_cpu_cell + right, first_gpu_cell + right, num_cells - right, &fg->fonts[rf.font_idx], rf, fg, false, tc, dir);
                render_groups(fg, rf, center_glyph, tc, rtl);
            }
            return;
        }
    }
    render_groups(fg, rf, center_glyph, tc, rtl);
}

static void
render_box_run(FontGroup *fg, CPUCell *first_cpu_cell, GPUCell *first_gpu_cell, index_type num_cells, RunFont rf, const TextCache *tc) {
    while (num_cells) {
        render_box_cell(fg, rf, first_cpu_cell, first_gpu_cell, tc);
        num_cells -= rf.scale;
        first_cpu_cell += rf.scale;
        first_gpu_cell += rf.scale;
    }
}

static void
render_run(
    FontGroup *fg,
    CPUCell *first_cpu_cell,
    GPUCell *first_gpu_cell,
    index_type num_cells,
    RunFont rf,
    bool pua_space_ligature,
    bool center_glyph,
    int cursor_offset,
    DisableLigature disable_ligature_strategy,
    const TextCache *tc,
    ShapeDirection dir) {
    switch (rf.font_idx) {
        default:
            // Runs with a guessed direction, all the runs of a screen without bidi, get a copy with no code for the other
            // directions
            if (dir == DIRECTION_GUESS)
                render_shaped_run(
                    fg,
                    first_cpu_cell,
                    first_gpu_cell,
                    num_cells,
                    rf,
                    pua_space_ligature,
                    center_glyph,
                    cursor_offset,
                    disable_ligature_strategy,
                    tc,
                    DIRECTION_GUESS);
            else
                render_shaped_run(
                    fg, first_cpu_cell, first_gpu_cell, num_cells, rf, pua_space_ligature, center_glyph, cursor_offset, disable_ligature_strategy, tc, dir);
            break;
        case BLANK_FONT:
            while (num_cells--) {
                first_gpu_cell->sprite_idx = 0;
                first_cpu_cell++;
                first_gpu_cell++;
            }
            break;
        case BOX_FONT: render_box_run(fg, first_cpu_cell, first_gpu_cell, num_cells, rf, tc); break;
        case GLYPH_FONT:
            if (pua_space_ligature) {
                // A registered glyph followed by spaces, rendered across all the cells
                render_registered_glyph(fg, rf, first_cpu_cell, first_gpu_cell, num_cells, num_cells, tc);
                break;
            }
            while (num_cells) {
                // Never write past the end of the run, even for a multicell
                // char that is cut off
                const unsigned cols = MIN(num_cells, MAX(1u, first_cpu_cell->is_multicell ? mcd_x_limit(first_cpu_cell) : 1u));
                const unsigned glyph_width = first_cpu_cell->is_multicell ? first_cpu_cell->width : 1;
                render_registered_glyph(fg, rf, first_cpu_cell, first_gpu_cell, cols, MAX(1u, glyph_width), tc);
                num_cells -= cols;
                first_cpu_cell += cols;
                first_gpu_cell += cols;
            }
            break;
        case MISSING_FONT:
            while (num_cells--) {
                first_gpu_cell->sprite_idx = MISSING_GLYPH;
                first_cpu_cell++;
                first_gpu_cell++;
            }
            break;
    }
}

static bool
is_non_emoji_dingbat(char_type ch, CharProps cp) {
    switch (ch) {
        START_ALLOW_CASE_RANGE
        case 0x2700 ... 0x27bf:
        case 0x1f100 ... 0x1f1ff: return !cp.is_emoji; END_ALLOW_CASE_RANGE
    }
    return false;
}

static unsigned int
cell_cap_for_codepoint(const char_type cp) {
    unsigned int ans = UINT_MAX;
    for (size_t i = 0; i < num_narrow_symbols; i++) {
        SymbolMap *sm = narrow_symbols + i;
        if (sm->left <= cp && cp <= sm->right) ans = sm->font_idx;
    }
    return ans;
}

static bool
run_fonts_are_equal(const RunFont *a, const RunFont *b) {
    return a->font_idx == b->font_idx && a->scale == b->scale && a->subscale_n == b->subscale_n && a->subscale_d == b->subscale_d &&
           a->align.val == b->align.val && a->multicell_y == b->multicell_y;
}

static bool
char_intersects_cursor(index_type lnum, const RenderCursor *cursor) {
    // Whether the cell in the column of the cursor of the line lnum is in the char under the cursor
    return cursor->char_top <= lnum && lnum < cursor->char_limit;
}

// The maximum width in cells of a multicell char that is rendered when split, see render_line()
#define MAX_SPLIT_CHAR_WIDTH 64u
#define MAX_SPLIT_CHARS_PER_LINE 16u

static void
render_split_multicell_char(
    FONTS_DATA_HANDLE fg, const Line *line, index_type start, index_type count, DisableLigature strategy, ListOfChars *lc, const uint8_t *levels) {
    // Render a multicell char whose cells [start, start + count) are all of its
    // cells in the line, the others being elsewhere, by rendering the complete
    // char in a scratch line, at the level of its cells in the line, and copying
    // the sprites of the cells in the line
    const CPUCell *first = line->cpu_cells + start;
    const index_type width = mcd_x_limit(first);
    if (width > MAX_SPLIT_CHAR_WIDTH || first->x + count > width) return;
    CPUCell cells[MAX_SPLIT_CHAR_WIDTH];
    RenderCell render_cells[MAX_SPLIT_CHAR_WIDTH] = {0};
    for (index_type x = 0; x < width; x++) {
        cells[x] = *first;
        cells[x].x = x;
    }
    Line scratch = *line;
    scratch.cpu_cells = cells;
    scratch.render_cells = render_cells;
    scratch.xnum = width;
    uint8_t scratch_levels[MAX_SPLIT_CHAR_WIDTH];
    if (levels) memset(scratch_levels, levels[start], width);
    render_line(fg, &scratch, 0, NULL, strategy, lc, levels ? scratch_levels : NULL);
    for (index_type k = 0; k < count; k++) line->render_cells[start + k].sprite_idx = render_cells[first->x + k].sprite_idx;
}

static bool
cell_is_space(const CPUCell *c) {
    return (!c->is_multicell || (c->width == 1 && c->scale == 1)) && (cell_is_char(c, ' ') || cell_is_char(c, 0x2002)); // space or en-space
}

static index_type
level_stretch_end(const uint8_t *levels, index_type i, index_type xnum) {
    index_type end = i + 1;
    while (end < xnum && levels[end] == levels[i]) end++;
    return end;
}

// levels is NULL or has one embedding level per cell, indexed by logical x, odd meaning RTL and BIDI_LEVEL_FIXED a direction
// guessed from the text. The continuation cells (x > 0) of a multicell character have the level of its first cell, as the
// bidi engine guarantees
void
render_line(
    FONTS_DATA_HANDLE fg_,
    Line *line,
    index_type lnum,
    const RenderCursor *render_cursor,
    DisableLigature disable_ligature_strategy,
    ListOfChars *lc,
    const uint8_t *levels) {
    const Cursor *cursor = render_cursor ? render_cursor->cursor : NULL;
#define RENDER                                                                                                          \
    if (run_font.font_idx != NO_FONT && i > first_cell_in_run) {                                                        \
        int cursor_offset = -1;                                                                                         \
        if (disable_ligature_at_cursor && first_cell_in_run <= cursor->x && cursor->x <= i && cursor->x < line->xnum && \
            char_intersects_cursor(lnum, render_cursor))                                                                \
            cursor_offset = cursor->x - first_cell_in_run;                                                              \
        render_run(                                                                                                     \
            fg,                                                                                                         \
            line->cpu_cells + first_cell_in_run,                                                                        \
            gpu_cells + first_cell_in_run,                                                                              \
            i - first_cell_in_run,                                                                                      \
            run_font,                                                                                                   \
            false,                                                                                                      \
            center_glyph,                                                                                               \
            cursor_offset,                                                                                              \
            disable_ligature_strategy,                                                                                  \
            line->text_cache,                                                                                           \
            dir);                                                                                                       \
    }
    if (!line->render_cells) return; // lines without render data cannot be rendered
    const bool stamped = line->attrs.bidi_stamp != BIDI_STAMP_NONE;
    const ShapeDirection no_level_dir = stamped ? DIRECTION_LTR : DIRECTION_GUESS;
    FontGroup *fg = (FontGroup *)fg_;
    GPUCell *gpu_cells = expanded_line_for_render(line);
    CellStyleTable *style_table = line_style_table(line);
    RunFont basic_font = {.scale = 1, .font_idx = NO_FONT}, run_font = basic_font, cell_font = basic_font;
    bool center_glyph = false;
    bool disable_ligature_at_cursor = cursor != NULL && disable_ligature_strategy == DISABLE_LIGATURES_CURSOR;
    index_type first_cell_in_run = 0, i = 0;
    struct {
        index_type start, count;
    } split_chars[MAX_SPLIT_CHARS_PER_LINE];
    unsigned num_split_chars = 0;
    // The first cell of the first split char that did not fit in split_chars, line->xnum when all fit
    index_type split_chars_overflow_at = line->xnum;
    // Each stretch of cells at one embedding level is rendered on its own, so runs never span two levels without a test
    // per cell
    while (i < line->xnum) {
        const index_type stretch_start = i;
        index_type end = line->xnum;
        ShapeDirection dir = no_level_dir;
        if (levels) {
            end = level_stretch_end(levels, i, line->xnum);
            dir = (levels[i] & 1) ? DIRECTION_RTL : levels[i] == BIDI_LEVEL_FIXED ? DIRECTION_GUESS : DIRECTION_LTR;
        }
        for (; i < end; i++) {
            cell_font = basic_font;
            CPUCell *cpu_cell = line->cpu_cells + i;
            if (cpu_cell->is_multicell) {
                // A multicell char can be split, with some of its columns in this
                // line and others elsewhere, by a horizontally scrolled smooth
                // scroll region. It must not be part of a run, as runs assume all
                // the cells of their chars are present, it is rendered separately,
                // after the runs. This includes a char cut off by the end of the
                // line, with its other cells in the overflow of a region.
                index_type num_incomplete = 0;
                if (cpu_cell->x) {
                    if (i == stretch_start || !continues_multicell_char_horizontally(cpu_cell - 1, cpu_cell, cpu_cell->x - 1)) {
                        num_incomplete = 1;
                        while (i + num_incomplete < end &&
                               continues_multicell_char_horizontally(cpu_cell + num_incomplete, cpu_cell, cpu_cell->x + num_incomplete))
                            num_incomplete++;
                    }
                } else if (mcd_x_limit(cpu_cell) > 1) {
                    index_type n = 1;
                    while (n < mcd_x_limit(cpu_cell) && i + n < end && continues_multicell_char_horizontally(cpu_cell + n, cpu_cell, n)) n++;
                    if (n < mcd_x_limit(cpu_cell)) num_incomplete = n;
                }
                if (num_incomplete) {
                    RENDER
                    if (num_split_chars < arraysz(split_chars)) {
                        split_chars[num_split_chars].start = i;
                        split_chars[num_split_chars++].count = num_incomplete;
                    } else split_chars_overflow_at = MIN(split_chars_overflow_at, i);
                    run_font = basic_font;
                    i += num_incomplete - 1;
                    first_cell_in_run = i + 1;
                    continue;
                }
                if (cpu_cell->x) {
                    // Skip the remaining cells of the char. Chars cut off by the
                    // end of the stretch are handled above, the bound is a safeguard.
                    if (cpu_cell->x + 1u < mcd_x_limit(cpu_cell)) i = MIN(i + (mcd_x_limit(cpu_cell) - cpu_cell->x - 1u), end - 1u);
                    continue;
                }
                cell_font.scale = cpu_cell->scale;
                cell_font.subscale_n = cpu_cell->subscale_n;
                cell_font.subscale_d = cpu_cell->subscale_d;
                cell_font.align.vertical = cpu_cell->valign;
                cell_font.align.horizontal = cpu_cell->halign;
                cell_font.multicell_y = cpu_cell->y;
            }
            text_in_cell(cpu_cell, line->text_cache, lc);
            bool is_main_font, is_emoji_presentation;
            GPUCell *gpu_cell = gpu_cells + i;
            const char_type first_ch = lc->chars[0];
            cell_font.font_idx = font_for_cell(fg, cpu_cell, gpu_cell, &is_main_font, &is_emoji_presentation, line->text_cache, lc);
            CharProps cp = char_props_for(first_ch);
            if (cell_font.font_idx != MISSING_FONT && ((!is_main_font && !is_emoji_presentation && cp.is_symbol) ||
                                                       (cell_font.font_idx != BOX_FONT && (is_private_use(cp))) || is_non_emoji_dingbat(first_ch, cp))) {
                unsigned int desired_cells = 1;
                if (cell_font.font_idx == GLYPH_FONT) {
                    // The width of the viewBox when it fits the height of the cell
                    const VGGlyph *g = cell_registered_glyph(cpu_cell, line->text_cache);
                    if (g) {
                        const double w = (double)g->placement.vb[2] / g->placement.vb[3] * fg->fcm.cell_height;
                        // Clamped before conversion, the number of cells is limited below in any case
                        desired_cells = (unsigned int)MAX(1., MIN(256., ceil(w / fg->fcm.cell_width - 0.001)));
                    }
                } else if (cell_font.font_idx > 0) {
                    Font *font = (fg->fonts + cell_font.font_idx);
                    glyph_index glyph_id = glyph_id_for_codepoint(font->face, first_ch);

                    int width = get_glyph_width(font->face, glyph_id);
                    desired_cells = (unsigned int)ceilf((float)width / fg->fcm.cell_width);
                }
                desired_cells = MIN(desired_cells, cell_cap_for_codepoint(first_ch));

                unsigned int num_spaces = 0;
                while (i + num_spaces + 1 < end && cell_is_space(line->cpu_cells + i + num_spaces + 1) && num_spaces < MAX_NUM_EXTRA_GLYPHS_PUA &&
                       num_spaces + 1 < desired_cells) {
                    num_spaces++;
                    // We have a private use char followed by space(s), render it as a multi-cell ligature.
                    // Ensure the space cell uses the foreground color from the PUA cell.
                    // This is needed because there are applications like
                    // Powerline that use PUA+space with different foreground colors
                    // for the space and the PUA. See for example: https://github.com/kovidgoyal/kitty/issues/467
                    // The colors are changed in the style of the cell, as the GPU gets colors from it
                    CPUCell *space_cpu_cell = line->cpu_cells + i + num_spaces;
                    const CellStyle *pua_style = style_table_get(style_table, cpu_cell->style_idx);
                    CellStyle st = *style_table_get(style_table, space_cpu_cell->style_idx);
                    st.fg = pua_style->fg;
                    st.decoration_fg = pua_style->decoration_fg;
                    space_cpu_cell->style_idx = style_table_intern(style_table, &st);
                }
                if (num_spaces) {
                    center_glyph = true;
                    RENDER
                    center_glyph = false;
                    render_run(
                        fg,
                        line->cpu_cells + i,
                        gpu_cells + i,
                        num_spaces + 1,
                        cell_font,
                        true,
                        center_glyph,
                        -1,
                        disable_ligature_strategy,
                        line->text_cache,
                        dir);
                    run_font = basic_font;
                    first_cell_in_run = i + num_spaces + 1;
                    i += num_spaces;
                    continue;
                }
            }
            if (run_font.font_idx == NO_FONT) run_font = cell_font;
            if (run_fonts_are_equal(&run_font, &cell_font)) continue;
            RENDER
            run_font = cell_font;
            first_cell_in_run = i;
        }
        RENDER
        run_font = basic_font;
        first_cell_in_run = i;
    }
#undef RENDER
    for (index_type x = 0; x < line->xnum; x++) line->render_cells[x].sprite_idx = gpu_cells[x].sprite_idx;
    // Must be after the sprites are copied, as rendering a line uses the shared render scratch space
    for (unsigned k = 0; k < num_split_chars; k++)
        render_split_multicell_char(fg_, line, split_chars[k].start, split_chars[k].count, disable_ligature_strategy, lc, levels);
    // Lines rarely have more split chars than fit in split_chars, find the others again
    for (index_type x = split_chars_overflow_at; x < line->xnum;) {
        if (!line->cpu_cells[x].is_multicell) {
            x++;
            continue;
        }
        const MulticellColumns cols = multicell_char_columns(line->cpu_cells, line->xnum, x);
        if (cols.start == x && !multicell_char_columns_are_complete(line->cpu_cells, cols))
            render_split_multicell_char(fg_, line, x, cols.limit - x, disable_ligature_strategy, lc, levels);
        x = MAX(cols.limit, x + 1);
    }
}

StringCanvas
render_simple_text(FONTS_DATA_HANDLE fg_, const char *text) {
    FontGroup *fg = (FontGroup *)fg_;
    if (fg->fonts_count && fg->medium_font_idx) return render_simple_text_impl(fg->fonts[fg->medium_font_idx].face, text, fg->fcm.baseline);
    StringCanvas ans = {0};
    return ans;
}

static void
clear_symbol_maps(void) {
    if (symbol_maps) {
        free(symbol_maps);
        symbol_maps = NULL;
        num_symbol_maps = 0;
    }
    if (narrow_symbols) {
        free(narrow_symbols);
        narrow_symbols = NULL;
        num_narrow_symbols = 0;
    }
}

typedef struct {
    unsigned int main, bold, italic, bi, num_symbol_fonts;
} DescriptorIndices;

DescriptorIndices descriptor_indices = {0};

static bool
set_symbol_maps(SymbolMap **maps, size_t *num, const PyObject *sm) {
    *num = PyTuple_GET_SIZE(sm);
    *maps = calloc(*num, sizeof(SymbolMap));
    if (*maps == NULL) {
        PyErr_NoMemory();
        return false;
    }
    for (size_t s = 0; s < *num; s++) {
        unsigned int left, right, font_idx;
        SymbolMap *x = *maps + s;
        if (!PyArg_ParseTuple(PyTuple_GET_ITEM(sm, s), "III", &left, &right, &font_idx)) return NULL;
        x->left = left;
        x->right = right;
        x->font_idx = font_idx;
    }
    return true;
}

static PyObject *
set_font_data(PyObject UNUSED *m, PyObject *args) {
    PyObject *sm, *ns;
    Py_CLEAR(descriptor_for_idx);
    if (!PyArg_ParseTuple(
            args,
            "OIIIIO!dO!",
            &descriptor_for_idx,
            &descriptor_indices.bold,
            &descriptor_indices.italic,
            &descriptor_indices.bi,
            &descriptor_indices.num_symbol_fonts,
            &PyTuple_Type,
            &sm,
            &OPT(font_size),
            &PyTuple_Type,
            &ns))
        return NULL;
    Py_INCREF(descriptor_for_idx);
    free_font_groups();
    clear_symbol_maps();
    set_symbol_maps(&symbol_maps, &num_symbol_maps, sm);
    set_symbol_maps(&narrow_symbols, &num_narrow_symbols, ns);
    Py_RETURN_NONE;
}

static void
send_prerendered_sprites(FontGroup *fg) {
    // blank cell
    ensure_canvas_can_fit(fg, 1, 1);
    DecorationMetadata dm = {.start_idx = 5};
    current_send_sprite_to_gpu(fg, fg->canvas.buf, dm, fg->fcm);
    const unsigned cell_area = fg->fcm.cell_height * fg->fcm.cell_width;
    RAII_ALLOC(uint8_t, alpha_mask, malloc(cell_area));
    if (!alpha_mask) fatal("Out of memory");
    Region r = {.right = fg->fcm.cell_width, .bottom = fg->fcm.cell_height};
#define do_one(call)                                                                                         \
    memset(alpha_mask, 0, cell_area);                                                                        \
    call;                                                                                                    \
    ensure_canvas_can_fit(fg, 1, 1); /* clear canvas */                                                      \
    render_alpha_mask(alpha_mask, fg->canvas.buf, &r, &r, fg->fcm.cell_width, fg->fcm.cell_width, 0xffffff); \
    current_send_sprite_to_gpu(fg, fg->canvas.buf, dm, fg->fcm);

    // If you change the mapping of these cells you will need to change
    // BEAM_IDX in shader.c and STRIKE_SPRITE_INDEX in
    // shaders.py and MISSING_GLYPH in font.c and dec_idx above
    do_one(add_missing_glyph(alpha_mask, fg->fcm));
    const double line_scale = line_thickness_scale_for_font_size((FONTS_DATA_HANDLE)fg);
    do_one(add_beam_cursor(alpha_mask, fg->fcm, fg->logical_dpi_x, line_scale));
    do_one(add_underline_cursor(alpha_mask, fg->fcm, fg->logical_dpi_y, line_scale));
    do_one(add_hollow_cursor(alpha_mask, fg->fcm, fg->logical_dpi_x, fg->logical_dpi_y, line_scale));
    RunFont rf = {.scale = 1};
    Region rg = {.bottom = fg->fcm.cell_height, .right = fg->fcm.cell_width};
    sprite_index actual_dec_idx = index_for_decorations(fg, rf, rg, rg, fg->fcm).start_idx;
    if (actual_dec_idx != dm.start_idx) fatal("dec_idx: %u != actual_dec_idx: %u", dm.start_idx, actual_dec_idx);

#undef do_one
}

static size_t
initialize_font(FontGroup *fg, unsigned int desc_idx, const char *ftype) {
    PyObject *d = PyObject_CallFunction(descriptor_for_idx, "I", desc_idx);
    if (d == NULL) {
        PyErr_Print();
        fatal("Failed for %s font", ftype);
    }
    bool bold = PyObject_IsTrue(PyTuple_GET_ITEM(d, 1));
    bool italic = PyObject_IsTrue(PyTuple_GET_ITEM(d, 2));
    PyObject *x = PyTuple_GET_ITEM(d, 0);
    PyObject *face = PyUnicode_Check(x) ? face_from_path(PyUnicode_AsUTF8(x), 0, (FONTS_DATA_HANDLE)fg) : desc_to_face(x, (FONTS_DATA_HANDLE)fg);
    Py_CLEAR(d);
    if (face == NULL) {
        PyErr_Print();
        fatal("Failed to convert descriptor to face for %s font", ftype);
    }
    size_t idx = fg->fonts_count++;
    bool ok = init_font(fg->fonts + idx, face, bold, italic, false);
    Py_CLEAR(face);
    if (!ok) {
        if (PyErr_Occurred()) { PyErr_Print(); }
        fatal("Failed to initialize %s font: %zu", ftype, idx);
    }
    return idx;
}

static void
initialize_font_group(FontGroup *fg) {
    fg->fonts_capacity = 10 + descriptor_indices.num_symbol_fonts;
    fg->fonts = calloc(fg->fonts_capacity, sizeof(Font));
    if (fg->fonts == NULL) fatal("Out of memory allocating fonts array");
    fg->fonts_count = 1; // the 0 index font is the box font
    if (!init_hash_tables(fg->fonts)) fatal("Out of memory");
    vt_init(&fg->fallback_font_map);
    vt_init(&fg->scaled_font_map);
    vt_init(&fg->decorations_index_map);
    vt_init(&fg->glyph_sprites);
    vt_init(&fg->glyph_sprite_positions);
    zero_at_ptr(&fg->single_holes);
    zero_at_ptr(&fg->pair_holes);
    fg->glyph_protocol_sprite_count = 0;
#define I(attr)                                                                                             \
    if (descriptor_indices.attr) fg->attr##_font_idx = initialize_font(fg, descriptor_indices.attr, #attr); \
    else fg->attr##_font_idx = -1;
    fg->medium_font_idx = initialize_font(fg, 0, "medium");
    I(bold);
    I(italic);
    I(bi);
#undef I
    fg->first_symbol_font_idx = fg->fonts_count;
    fg->first_fallback_font_idx = fg->fonts_count;
    fg->fallback_fonts_count = 0;
    for (size_t i = 0; i < descriptor_indices.num_symbol_fonts; i++) {
        initialize_font(fg, descriptor_indices.bi + 1 + i, "symbol_map");
        fg->first_fallback_font_idx++;
    }
#undef I
    calc_cell_metrics(fg, fg->fonts[fg->medium_font_idx].face);
    ensure_canvas_can_fit(fg, 8, 1);
    sprite_tracker_set_layout(&fg->sprite_tracker, fg->fcm.cell_width, fg->fcm.cell_height);
    // rescale the symbol_map faces for the desired cell height, this is how fallback fonts are sized as well
    for (size_t i = 0; i < descriptor_indices.num_symbol_fonts; i++) {
        Font *font = fg->fonts + i + fg->first_symbol_font_idx;
        set_size_for_face(font->face, fg->fcm.cell_height, true, (FONTS_DATA_HANDLE)fg);
    }
    ScaledFontData sfd = {.fcm = fg->fcm, .font_sz_in_pts = fg->font_sz_in_pts};
    vt_insert(&fg->scaled_font_map, 1.f, sfd);
}


void
send_prerendered_sprites_for_window(OSWindow *w) {
    FontGroup *fg = (FontGroup *)w->fonts_data;
    if (!fg->sprite_map) {
        fg->sprite_map = alloc_sprite_map();
        send_prerendered_sprites(fg);
    }
}

FONTS_DATA_HANDLE
load_fonts_data(double font_sz_in_pts, double dpi_x, double dpi_y) {
    FontGroup *fg = font_group_for(font_sz_in_pts, dpi_x, dpi_y);
    return (FONTS_DATA_HANDLE)fg;
}

static void
finalize(void) {
    Py_CLEAR(python_send_to_gpu_impl);
    free(render_scratch.cells);
    zero_at_ptr(&render_scratch);
    clear_symbol_maps();
    Py_CLEAR(descriptor_for_idx);
    free_font_groups();
    free(ligature_types);
    if (harfbuzz_buffer) {
        hb_buffer_destroy(harfbuzz_buffer);
        harfbuzz_buffer = NULL;
    }
    free(group_state.groups);
    free(group_state.info_storage);
    free(group_state.pos_storage);
    group_state.groups = NULL;
    group_state.info_storage = NULL;
    group_state.pos_storage = NULL;
    group_state.info = NULL;
    group_state.positions = NULL;
    group_state.groups_capacity = 0;
    group_state.glyph_capacity = 0;
    free(global_glyph_render_scratch.glyphs);
    free(global_glyph_render_scratch.sprite_positions);
    free(global_glyph_render_scratch.info);
    free(global_glyph_render_scratch.positions);
    if (global_glyph_render_scratch.lc) {
        cleanup_list_of_chars(global_glyph_render_scratch.lc);
        free(global_glyph_render_scratch.lc);
    }
    global_glyph_render_scratch = (GlyphRenderScratch){0};
    free(shape_buffer.codepoints);
    free(shape_buffer.cells_at);
    zero_at_ptr(&shape_buffer);
}

static PyObject *
sprite_map_set_layout(PyObject UNUSED *self, PyObject *args) {
    unsigned int w, h;
    if (!PyArg_ParseTuple(args, "II", &w, &h)) return NULL;
    if (!num_font_groups) {
        PyErr_SetString(PyExc_RuntimeError, "must create font group first");
        return NULL;
    }
    sprite_tracker_set_layout(&font_groups->sprite_tracker, w, h);
    Py_RETURN_NONE;
}

static PyObject *
test_sprite_position_increment(PyObject UNUSED *self, PyObject *args UNUSED) {
    if (!num_font_groups) {
        PyErr_SetString(PyExc_RuntimeError, "must create font group first");
        return NULL;
    }
    FontGroup *fg = font_groups;
    unsigned int x, y, z;
    sprite_index_to_pos(current_sprite_index(&fg->sprite_tracker), fg->sprite_tracker.xnum, fg->sprite_tracker.ynum, &x, &y, &z);
    if (!do_increment(fg)) return NULL;
    return Py_BuildValue("III", x, y, z);
}

static PyObject *
test_sprite_tracker_ynum(PyObject UNUSED *self, PyObject *args UNUSED) {
    if (!num_font_groups) {
        PyErr_SetString(PyExc_RuntimeError, "must create font group first");
        return NULL;
    }
    return PyLong_FromUnsignedLong(font_groups->sprite_tracker.ynum);
}

static PyObject *
set_send_sprite_to_gpu(PyObject UNUSED *self, PyObject *func) {
    Py_CLEAR(python_send_to_gpu_impl);
    if (func != Py_None) {
        python_send_to_gpu_impl = func;
        Py_INCREF(python_send_to_gpu_impl);
    }
    Py_RETURN_NONE;
}

static PyObject *
test_canvas_size(PyObject UNUSED *self, PyObject UNUSED *args) {
    if (!num_font_groups) {
        PyErr_SetString(PyExc_RuntimeError, "must create font group first");
        return NULL;
    }
    return PyLong_FromSize_t(font_groups->canvas.size_in_bytes);
}

static PyObject *
test_render_line(PyObject UNUSED *self, PyObject *args) {
    PyObject *line;
    const char *levels = NULL;
    Py_ssize_t num_levels = 0;
    if (!PyArg_ParseTuple(args, "O!|z#", &Line_Type, &line, &levels, &num_levels)) return NULL;
    if (!line_styles_are_valid((Line *)line)) return NULL;
    if (!num_font_groups) {
        PyErr_SetString(PyExc_RuntimeError, "must create font group first");
        return NULL;
    }
    if (levels && num_levels != (Py_ssize_t)((Line *)line)->xnum) {
        PyErr_SetString(PyExc_ValueError, "levels must have one byte per cell");
        return NULL;
    }
    if (levels) {
        const Line *l = (Line *)line;
        for (index_type i = 1; i < l->xnum; i++) {
            if (l->cpu_cells[i].is_multicell && l->cpu_cells[i].x > 0 && levels[i] != levels[i - 1]) {
                PyErr_SetString(PyExc_ValueError, "levels must give a multicell char's cells one level");
                return NULL;
            }
        }
    }
    RAII_ListOfChars(lc);
    render_line((FONTS_DATA_HANDLE)font_groups, (Line *)line, 0, NULL, DISABLE_LIGATURES_NEVER, &lc, (const uint8_t *)levels);
    Py_RETURN_NONE;
}

static PyObject *
render_decoration(PyObject *self UNUSED, PyObject *args) {
    const char *which;
    FontCellMetrics fcm = {0};
    double dpi = 96.0;
    if (!PyArg_ParseTuple(args, "sIIII|d", &which, &fcm.cell_width, &fcm.cell_height, &fcm.underline_position, &fcm.underline_thickness, &dpi)) return NULL;
    PyObject *ans = PyBytes_FromStringAndSize(NULL, (Py_ssize_t)fcm.cell_width * fcm.cell_height);
    if (!ans) return NULL;
    memset(PyBytes_AS_STRING(ans), 0, PyBytes_GET_SIZE(ans));
#define u(x) else if (strcmp(which, #x) == 0) add_##x##_underline((uint8_t *)PyBytes_AS_STRING(ans), fcm)
    if (0) {}
    u(curl);
    u(dashed);
    u(dotted);
    u(double);
    u(straight);
    else if (strcmp(which, "strikethrough") == 0) add_strikethrough((uint8_t *)PyBytes_AS_STRING(ans), fcm);
    else if (strcmp(which, "missing") == 0) add_missing_glyph((uint8_t *)PyBytes_AS_STRING(ans), fcm);
    else if (strcmp(which, "beam_cursor") == 0) add_beam_cursor((uint8_t *)PyBytes_AS_STRING(ans), fcm, dpi, 1.0);
    else if (strcmp(which, "underline_cursor") == 0) add_underline_cursor((uint8_t *)PyBytes_AS_STRING(ans), fcm, dpi, 1.0);
    else if (strcmp(which, "hollow_cursor") == 0) add_hollow_cursor((uint8_t *)PyBytes_AS_STRING(ans), fcm, dpi, dpi, 1.0); else {
        Py_CLEAR(ans);
        PyErr_Format(PyExc_KeyError, "Unknown decoration type: %s", which);
    }
    return ans;
#undef u
}

static PyObject *
concat_cells(PyObject UNUSED *self, PyObject *args) {
    // Concatenate cells returning RGBA data
    unsigned int cell_width, cell_height;
    int is_32_bit;
    PyObject *cells;
    unsigned long bgcolor = 0;
    if (!PyArg_ParseTuple(args, "IIpO!|k", &cell_width, &cell_height, &is_32_bit, &PyTuple_Type, &cells, &bgcolor)) return NULL;
    size_t num_cells = PyTuple_GET_SIZE(cells), r, c, i;
    PyObject *ans = PyBytes_FromStringAndSize(NULL, (size_t)4 * cell_width * cell_height * num_cells);
    if (ans == NULL) return PyErr_NoMemory();
    if (!cell_width || !cell_height || !num_cells) return ans;
    pixel *dest = (pixel *)PyBytes_AS_STRING(ans);
    const uint8_t bg_r = (bgcolor >> 16) & 0xff, bg_g = (bgcolor >> 8) & 0xff, bg_b = bgcolor & 0xff;
    RAII_ALLOC(uint8_t, rgba, is_32_bit ? malloc((size_t)4 * cell_width) : NULL);
    if (is_32_bit && !rgba) {
        Py_DECREF(ans);
        return PyErr_NoMemory();
    }
    for (r = 0; r < cell_height; r++) {
        for (c = 0; c < num_cells; c++) {
            void *s = ((uint8_t *)PyBytes_AS_STRING(PyTuple_GET_ITEM(cells, c)));
            if (is_32_bit) {
                // sprite pixels are 0xRRGGBBAA, convert them to RGBA bytes
                pixel *src = (pixel *)s + cell_width * r;
                uint8_t *d = (uint8_t *)dest;
                for (i = 0; i < cell_width; i++) {
                    rgba[4 * i] = (src[i] >> 24) & 0xff;
                    rgba[4 * i + 1] = (src[i] >> 16) & 0xff;
                    rgba[4 * i + 2] = (src[i] >> 8) & 0xff;
                    rgba[4 * i + 3] = src[i] & 0xff;
                    d[4 * i] = bg_r;
                    d[4 * i + 1] = bg_g;
                    d[4 * i + 2] = bg_b;
                    d[4 * i + 3] = 0xff;
                }
                blend_over_opaque(d, 4, rgba, cell_width);
                dest += cell_width;
            } else {
                // white text with the sprite pixels as its alpha, blended onto bgcolor
                uint8_t *src = (uint8_t *)s + cell_width * r;
                uint8_t *d = (uint8_t *)dest;
                for (i = 0; i < cell_width; i++) {
                    const uint32_t a = src[i];
                    d[4 * i] = (uint8_t)((255 * a + bg_r * (255 - a)) / 255);
                    d[4 * i + 1] = (uint8_t)((255 * a + bg_g * (255 - a)) / 255);
                    d[4 * i + 2] = (uint8_t)((255 * a + bg_b * (255 - a)) / 255);
                    d[4 * i + 3] = 0xff;
                }
                dest += cell_width;
            }
        }
    }
    return ans;
}

static PyObject *
current_fonts(PyObject *self UNUSED, PyObject *args) {
    unsigned long long os_window_id = 0;
    if (!PyArg_ParseTuple(args, "|K", &os_window_id)) return NULL;
    if (!num_font_groups) {
        PyErr_SetString(PyExc_RuntimeError, "must create font group first");
        return NULL;
    }
    FontGroup *fg = font_groups;
    if (os_window_id) {
        OSWindow *os_window = os_window_for_id(os_window_id);
        if (!os_window) {
            PyErr_SetString(PyExc_KeyError, "no oswindow with the specified id exists");
            return NULL;
        }
        fg = (FontGroup *)os_window->fonts_data;
    }
    RAII_PyObject(ans, PyDict_New());
    if (!ans) return NULL;
#define SET(key, val)                                                                   \
    {                                                                                   \
        if (PyDict_SetItemString(ans, #key, fg->fonts[val].face) != 0) { return NULL; } \
    }
    SET(medium, fg->medium_font_idx);
    if (fg->bold_font_idx > 0) SET(bold, fg->bold_font_idx);
    if (fg->italic_font_idx > 0) SET(italic, fg->italic_font_idx);
    if (fg->bi_font_idx > 0) SET(bi, fg->bi_font_idx);
    unsigned num_symbol_fonts = fg->first_fallback_font_idx - fg->first_symbol_font_idx;
    RAII_PyObject(ss, PyTuple_New(num_symbol_fonts));
    if (!ss) return NULL;
    for (size_t i = 0; i < num_symbol_fonts; i++) {
        Py_INCREF(fg->fonts[fg->first_symbol_font_idx + i].face);
        PyTuple_SET_ITEM(ss, i, fg->fonts[fg->first_symbol_font_idx + i].face);
    }
    if (PyDict_SetItemString(ans, "symbol", ss) != 0) return NULL;
    RAII_PyObject(ff, PyTuple_New(fg->fallback_fonts_count));
    if (!ff) return NULL;
    for (size_t i = 0; i < fg->fallback_fonts_count; i++) {
        Py_INCREF(fg->fonts[fg->first_fallback_font_idx + i].face);
        PyTuple_SET_ITEM(ff, i, fg->fonts[fg->first_fallback_font_idx + i].face);
    }
    if (PyDict_SetItemString(ans, "fallback", ff) != 0) return NULL;
#define p(x)                                                    \
    {                                                           \
        RAII_PyObject(t, PyFloat_FromDouble(fg->x));            \
        if (!t) return NULL;                                    \
        if (PyDict_SetItemString(ans, #x, t) != 0) return NULL; \
    }
    p(font_sz_in_pts);
    p(logical_dpi_x);
    p(logical_dpi_y);
#undef p
    Py_INCREF(ans);
    return ans;
#undef SET
}

static PyObject *
get_fallback_font(PyObject UNUSED *self, PyObject *args) {
    if (!num_font_groups) {
        PyErr_SetString(PyExc_RuntimeError, "must create font group first");
        return NULL;
    }
    PyObject *text;
    int bold, italic;
    if (!PyArg_ParseTuple(args, "Upp", &text, &bold, &italic)) return NULL;
    GPUCell gpu_cell = {0};
    CPUCell cpu_cell = {0};
    RAII_ListOfChars(lc);
    lc.count = PyUnicode_GET_LENGTH(text);
    ensure_space_for_chars(&lc, lc.count);
    if (!PyUnicode_AsUCS4(text, lc.chars, lc.capacity, 1)) return NULL;
    if (bold) gpu_cell.attrs.bold = true;
    if (italic) gpu_cell.attrs.italic = true;
    FontGroup *fg = font_groups;
    ssize_t ans = fallback_font(fg, &cpu_cell, &gpu_cell, &lc);
    if (ans == MISSING_FONT) {
        PyErr_SetString(PyExc_ValueError, "No fallback font found");
        return NULL;
    }
    if (ans < 0) {
        PyErr_SetString(PyExc_ValueError, "Too many fallback fonts");
        return NULL;
    }
    return Py_NewRef(fg->fonts[ans].face);
}

static PyObject *
create_test_font_group(PyObject *self UNUSED, PyObject *args) {
    double sz, dpix, dpiy;
    if (!PyArg_ParseTuple(args, "ddd", &sz, &dpix, &dpiy)) return NULL;
    FontGroup *fg = font_group_for(sz, dpix, dpiy);
    if (!fg->sprite_map) send_prerendered_sprites(fg);
    return Py_BuildValue("III", fg->fcm.cell_width, fg->fcm.cell_height, fg->fcm.baseline);
}

static PyObject *
free_font_data(PyObject *self UNUSED, PyObject *args UNUSED) {
    finalize();
    Py_RETURN_NONE;
}

PyTypeObject ParsedFontFeature_Type;

ParsedFontFeature *
parse_font_feature(const char *spec) {
    ParsedFontFeature *self = (ParsedFontFeature *)ParsedFontFeature_Type.tp_alloc(&ParsedFontFeature_Type, 0);
    if (self != NULL) {
        if (!hb_feature_from_string(spec, -1, &self->feature)) {
            PyErr_Format(PyExc_ValueError, "%s is not a valid font feature", spec);
            Py_CLEAR(self);
        }
    }
    return self;
}

static PyObject *
parsed_font_feature_new(PyTypeObject *type UNUSED, PyObject *args, PyObject *kwds UNUSED) {
    const char *s;
    if (!PyArg_ParseTuple(args, "s", &s)) return NULL;
    return (PyObject *)parse_font_feature(s);
}

static PyObject *
parsed_font_feature_str(PyObject *self_) {
    char buf[128];
    hb_feature_to_string(&((ParsedFontFeature *)self_)->feature, buf, arraysz(buf));
    return PyUnicode_FromString(buf);
}

static PyObject *
parsed_font_feature_repr(PyObject *self_) {
    RAII_PyObject(s, parsed_font_feature_str(self_));
    return s ? PyObject_Repr(s) : NULL;
}


static PyObject *
parsed_font_feature_cmp(PyObject *self, PyObject *other, int op) {
    if (op != Py_EQ && op != Py_NE) Py_RETURN_NOTIMPLEMENTED;
    if (!PyObject_TypeCheck(other, &ParsedFontFeature_Type)) {
        if (op == Py_EQ) Py_RETURN_FALSE;
        Py_RETURN_TRUE;
    }
    ParsedFontFeature *a = (ParsedFontFeature *)self, *b = (ParsedFontFeature *)other;
    PyObject *ret = Py_True;
    if (memcmp(&a->feature, &b->feature, sizeof(hb_feature_t)) == 0) {
        if (op == Py_NE) ret = Py_False;
    } else {
        if (op == Py_EQ) ret = Py_False;
    }
    Py_INCREF(ret);
    return ret;
}

static Py_hash_t
parsed_font_feature_hash(PyObject *s) {
    ParsedFontFeature *self = (ParsedFontFeature *)s;
    if (!self->hash_computed) {
        self->hash_computed = true;
        self->hashval = vt_hash_bytes(&self->feature, sizeof(hb_feature_t));
    }
    return self->hashval;
}

static PyObject *
parsed_font_feature_call(PyObject *s, PyObject *args, PyObject *kwargs UNUSED) {
    ParsedFontFeature *self = (ParsedFontFeature *)s;
    void *dest = PyLong_AsVoidPtr(args);
    memcpy(dest, &self->feature, sizeof(hb_feature_t));
    Py_RETURN_NONE;
}

PyTypeObject ParsedFontFeature_Type = {
    PyVarObject_HEAD_INIT(NULL, 0).tp_name = "kitty.fast_data_types.ParsedFontFeature",
    .tp_basicsize = sizeof(ParsedFontFeature),
    .tp_flags = Py_TPFLAGS_DEFAULT,
    .tp_doc = "FontFeature",
    .tp_new = parsed_font_feature_new,
    .tp_str = parsed_font_feature_str,
    .tp_repr = parsed_font_feature_repr,
    .tp_richcompare = parsed_font_feature_cmp,
    .tp_hash = parsed_font_feature_hash,
    .tp_call = parsed_font_feature_call,
};

static PyObject *
pyspecialize_font_descriptor(PyObject *self UNUSED, PyObject *args) {
    PyObject *desc;
    double font_sz, dpi_x, dpi_y;
    if (!PyArg_ParseTuple(args, "Offf", &desc, &font_sz, &dpi_x, &dpi_y)) return NULL;
    return specialize_font_descriptor(desc, font_sz, dpi_x, dpi_y);
}

static PyObject *
set_allow_use_of_box_fonts(PyObject *self UNUSED, PyObject *val) {
    allow_use_of_box_fonts = PyObject_IsTrue(val);
    Py_RETURN_NONE;
}

static PyObject *
set_glyph_protocol_sprite_limits(PyObject *self UNUSED, PyObject *args) {
    size_t total = 65536u, per_window = 16384u, per_glyph = 1024u;
    if (!PyArg_ParseTuple(args, "|nnn", &total, &per_window, &per_glyph)) return NULL;
    MAX_GLYPH_PROTOCOL_SPRITES = total;
    MAX_GLYPH_PROTOCOL_SPRITES_PER_WINDOW = per_window;
    MAX_GLYPH_PROTOCOL_ENTRIES_PER_GLYPH = per_glyph;
    Py_RETURN_NONE;
}

static PyObject *
sprite_idx_to_pos(PyObject *self UNUSED, PyObject *args) {
    unsigned x, y, z, idx, xnum, ynum;
    if (!PyArg_ParseTuple(args, "III", &idx, &xnum, &ynum)) return NULL;
    sprite_index_to_pos(idx, xnum, ynum, &x, &y, &z);
    return Py_BuildValue("III", x, y, z);
}

static PyObject *
pyrender_box_char(PyObject *self UNUSED, PyObject *args) {
    unsigned int ch;
    unsigned long width, height;
    double dpi_x = 96., dpi_y = 96., scale = 1.;
    if (!PyArg_ParseTuple(args, "Ikk|ddd", &ch, &width, &height, &scale, &dpi_x, &dpi_y)) return NULL;
    RAII_PyObject(ans, PyBytes_FromStringAndSize(NULL, width * 16 * height * 16));
    if (!ans) return NULL;
    render_box_char(ch, (uint8_t *)PyBytes_AS_STRING(ans), width, height, dpi_x, dpi_y, scale);
    if (_PyBytes_Resize(&ans, width * height) != 0) return NULL;
    return Py_NewRef(ans);
}

static PyMethodDef module_methods[] = {
    METHODB(set_font_data, METH_VARARGS),
    METHODB(sprite_idx_to_pos, METH_VARARGS),
    METHODB(set_glyph_protocol_sprite_limits, METH_VARARGS),
    METHODB(free_font_data, METH_NOARGS),
    METHODB(create_test_font_group, METH_VARARGS),
    METHODB(sprite_map_set_layout, METH_VARARGS),
    METHODB(test_sprite_position_increment, METH_NOARGS),
    METHODB(test_sprite_tracker_ynum, METH_NOARGS),
    METHODB(concat_cells, METH_VARARGS),
    METHODB(render_decoration, METH_VARARGS),
    METHODB(set_send_sprite_to_gpu, METH_O),
    METHODB(set_allow_use_of_box_fonts, METH_O),
    METHODB(test_shape, METH_VARARGS),
    METHODB(current_fonts, METH_VARARGS),
    METHODB(test_render_line, METH_VARARGS),
    METHODB(test_canvas_size, METH_NOARGS),
    METHODB(get_fallback_font, METH_VARARGS),
    {"specialize_font_descriptor", (PyCFunction)pyspecialize_font_descriptor, METH_VARARGS, ""},
    {"render_box_char", (PyCFunction)pyrender_box_char, METH_VARARGS, ""},
    {NULL, NULL, 0, NULL} /* Sentinel */
};

bool
init_fonts(PyObject *module) {
    vg_set_free_callback(on_vector_glyph_freed);
    harfbuzz_buffer = hb_buffer_create();
    if (harfbuzz_buffer == NULL || !hb_buffer_allocation_successful(harfbuzz_buffer) || !hb_buffer_pre_allocate(harfbuzz_buffer, 2048)) {
        PyErr_NoMemory();
        return false;
    }
    hb_buffer_set_cluster_level(harfbuzz_buffer, HB_BUFFER_CLUSTER_LEVEL_MONOTONE_CHARACTERS);
#define create_feature(feature, where)                                                            \
    {                                                                                             \
        if (!hb_feature_from_string(feature, sizeof(feature) - 1, &hb_features[where])) {         \
            PyErr_SetString(PyExc_RuntimeError, "Failed to create " feature " harfbuzz feature"); \
            return false;                                                                         \
        }                                                                                         \
    }
    create_feature("-liga", LIGA_FEATURE);
    create_feature("-dlig", DLIG_FEATURE);
    create_feature("-calt", CALT_FEATURE);
#undef create_feature
    if (PyModule_AddFunctions(module, module_methods) != 0) return false;
    if (PyType_Ready(&ParsedFontFeature_Type) < 0) return 0;
    if (PyModule_AddObject(module, "ParsedFontFeature", (PyObject *)&ParsedFontFeature_Type) != 0) return 0;
    Py_INCREF(&ParsedFontFeature_Type);

    return true;
}
