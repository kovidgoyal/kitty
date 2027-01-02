/*
 * graphics.c
 * Copyright (C) 2017 Kovid Goyal <kovid at kovidgoyal.net>
 *
 * Distributed under terms of the GPL3 license.
 */

#define GRAPHICS_INTERNAL_APIS
#include "graphics.h"
#include "state.h"
#include "gpu.h"
#include "resize.h"
#include "disk-cache.h"
#include "iqsort.h"
#include "safe-wrappers.h"
#include "simd-string.h"
#include "base64.h"

#include <sys/types.h>
#include <sys/stat.h>
#include <fcntl.h>
#include <sys/mman.h>
#include <stdlib.h>
#ifdef __OpenBSD__
#include <sha2.h>
#endif
#include <math.h>

#include <zlib.h>
#include <zstd.h>
#include <structmember.h>
#include "png-reader.h"
PyTypeObject GraphicsManager_Type;

#define MAX_IMAGE_DIMENSION 10000u
#define DEFAULT_STORAGE_LIMIT 320u * (1024u * 1024u)
#define REPORT_ERROR(...) \
    { log_error(__VA_ARGS__); }
#define RAII_CoalescedFrameData(name, initializer) __attribute__((cleanup(cfd_free))) CoalescedFrameData name = initializer

// caching {{{
#define member_size(type, member) sizeof(((type *)0)->member)
#define CACHE_KEY_BUFFER_SIZE (member_size(ImageAndFrame, image_id) + member_size(ImageAndFrame, frame_id) + member_size(GraphicsManager, cache_namespace))

static PyObject *
cache_of_image(const GraphicsManager *self, const Image *img) {
    return img->frames_cache ? img->frames_cache : self->disk_cache;
}

// The key of a frame of img in cache_of_image(). The frames of an image in
// the disk cache of another graphics manager have the namespace of self in
// their key, so they never clash with the keys of the other graphics manager.
static size_t
cache_key(const GraphicsManager *self, const Image *img, uint32_t frame_id, char *key) {
    size_t sz = 0;
#define a(x)                         \
    memcpy(key + sz, &x, sizeof(x)); \
    sz += sizeof(x);
    a(img->internal_id);
    a(frame_id);
    if (img->frames_cache) { a(self->cache_namespace); }
#undef a
    return sz;
}
#define CK(img, frame_id) key, cache_key(self, img, frame_id, key)

// Transfers ownership of *data (a malloc() allocated pointer) to the cache,
// setting it to NULL, on success. This avoids copying what are often many
// megabytes of image data. Note that *data must not be used afterwards, the
// cache write thread can free it at any time.
static bool
add_to_cache(GraphicsManager *self, const Image *img, uint32_t frame_id, void **data, const size_t sz, bool memory_only) {
    char key[CACHE_KEY_BUFFER_SIZE];
    // the frames of a copy are borrowed from the cache of another graphics manager, see grman_copy_images_for_pager()
    return add_to_disk_cache_move(cache_of_image(self, img), CK(img, frame_id), data, sz, memory_only, img->frames_cache != NULL);
}

static bool
remove_from_cache(GraphicsManager *self, const Image *img, uint32_t frame_id) {
    char key[CACHE_KEY_BUFFER_SIZE];
    return remove_from_disk_cache(cache_of_image(self, img), CK(img, frame_id));
}

static bool
read_from_cache(const GraphicsManager *self, const Image *img, uint32_t frame_id, void **data, size_t *sz) {
    char key[CACHE_KEY_BUFFER_SIZE];
    return read_from_disk_cache_simple(cache_of_image(self, img), CK(img, frame_id), data, sz, false);
}

// The size of the frames of the images of self in its disk cache, without
// those kept only for the copies of its images, see grman_copy_images_for_pager()
static size_t
cache_size(const GraphicsManager *self) {
    return disk_cache_owned_size(self->disk_cache);
}
#undef CK
// }}}


static inline id_type
next_id(id_type *counter) {
    id_type ans = ++(*counter);
    if (UNLIKELY(ans == 0)) ans = ++(*counter);
    return ans;
}
static const unsigned PARENT_DEPTH_LIMIT = 8;

GraphicsManager *
grman_alloc(bool for_paused_rendering) {
    GraphicsManager *self = (GraphicsManager *)GraphicsManager_Type.tp_alloc(&GraphicsManager_Type, 0);
    self->render_data.capacity = 64;
    self->render_data.item = calloc(self->render_data.capacity, sizeof(self->render_data.item[0]));
    self->storage_limit = DEFAULT_STORAGE_LIMIT;
    if (self->render_data.item == NULL) {
        PyErr_NoMemory();
        Py_CLEAR(self);
        return NULL;
    }
    vt_init(&self->images_by_internal_id);
    vt_init(&self->images_by_client_id);
    self->unverified.limit = &self->unverified.own_limit;
    static uint32_t cache_namespace_counter = 0;
    self->cache_namespace = ++cache_namespace_counter;
    if (!for_paused_rendering) {
        self->disk_cache = create_disk_cache();
        if (!self->disk_cache) {
            Py_CLEAR(self);
            return NULL;
        }
    }
    return self;
}

#define iter_refs(img) vt_create_for_loop(ref_map_itr, i, &((img)->refs_by_internal_id))

static void
free_refs_data(Image *img) {
    iter_refs(img) free(i.data->val);
    vt_cleanup(&img->refs_by_internal_id);
}

static void
free_load_data(LoadData *ld) {
    free(ld->buf);
    ld->buf_used = 0;
    ld->buf_capacity = 0;
    ld->buf = NULL;
    ld->data = NULL;
    ld->loading_for = (const ImageAndFrame){0};
}

// Moves the loaded image data into the cache. ld->data always aliases ld->buf,
// so the load data is left empty on success.
static bool
add_load_data_to_cache(GraphicsManager *self, const Image *img, uint32_t frame_id, bool memory_only) {
    LoadData *ld = &self->currently_loading;
    void *data = ld->data;
    if (!add_to_cache(self, img, frame_id, &data, ld->data_sz, memory_only)) return false;
    ld->buf = NULL;
    ld->data = NULL;
    ld->buf_used = 0;
    ld->buf_capacity = 0;
    return true;
}

static void *
clear_texture_ref(TextureRef **x) {
    if (*x) {
        if ((*x)->refcnt < 2) {
            if ((*x)->id) free_texture(&(*x)->id);
            free(*x);
            *x = NULL;
        } else (*x)->refcnt--;
    }
    return NULL;
}

static TextureRef *
incref_texture_ref(TextureRef *ref) {
    if (ref) ref->refcnt++;
    return ref;
}

static TextureRef *
new_texture_ref(void) {
    TextureRef *ans = calloc(1, sizeof(TextureRef));
    if (!ans) fatal("Out of memory allocating a TextureRef");
    ans->refcnt = 1;
    return ans;
}

static gpu_texture_t
texture_id_for_img(Image *img) {
    return img->texture ? img->texture->id : 0;
}

static void
free_image_resources(GraphicsManager *self, Image *img) {
    clear_texture_ref(&img->texture);
    // the copies of images for the scrollback pager, see
    // grman_copy_images_for_pager(), can be in a graphics manager without a
    // disk cache, their frames are in the disk cache of another
    if (self->disk_cache || img->frames_cache) {
        if (!remove_from_cache(self, img, img->root_frame.id) && PyErr_Occurred()) PyErr_Print();
        for (unsigned i = 0; i < img->extra_framecnt; i++) {
            if (!remove_from_cache(self, img, img->extra_frames[i].id) && PyErr_Occurred()) PyErr_Print();
        }
        // new data for the image goes into the disk cache of self
        Py_CLEAR(img->frames_cache);
    }
    if (img->extra_frames) {
        free(img->extra_frames);
        img->extra_frames = NULL;
    }
    free_refs_data(img);
    self->used_storage = img->used_storage <= self->used_storage ? self->used_storage - img->used_storage : 0;
}

static void
free_image(GraphicsManager *self, Image *img) {
    free_image_resources(self, img);
    free(img);
}

#define iter_images(grman) vt_create_for_loop(image_map_itr, i, &((grman)->images_by_internal_id))

static void
free_all_images(GraphicsManager *self) {
    iter_images(self) free_image(self, i.data->val);
    vt_cleanup(&self->images_by_internal_id);
    vt_cleanup(&self->images_by_client_id);
}

static void
dealloc(GraphicsManager *self) {
    free_all_images(self);
    free_load_data(&self->currently_loading);
    free_load_data(&self->private_loading);
    free(self->render_data.item);
    free(self->read_reply.buf);
    Py_CLEAR(self->disk_cache);
    Py_CLEAR(self->unverified.limit_owner);
    Py_TYPE(self)->tp_free((PyObject *)self);
}

static Image *
img_by_internal_id(const GraphicsManager *self, id_type id) {
    image_map_itr i = vt_get((image_map *)&self->images_by_internal_id, id);
    return vt_is_end(i) ? NULL : i.data->val;
}

// Images without a client id cannot be referred to by one, so there is none for zero
static Image *
img_by_client_id(const GraphicsManager *self, uint32_t id) {
    if (!id) return NULL;
    client_id_map_itr i = vt_get((client_id_map *)&self->images_by_client_id, id);
    return vt_is_end(i) ? NULL : i.data->val;
}

// Give an image of self that has no client id one, which no other image of self may have
static void
set_client_id(GraphicsManager *self, Image *img, uint32_t id) {
    img->client_id = id;
    if (id && vt_is_end(vt_insert(&self->images_by_client_id, id, img))) fatal("Out of memory");
}

static void
add_image(GraphicsManager *self, Image *img) {
    if (vt_is_end(vt_insert(&self->images_by_internal_id, img->internal_id, img))) fatal("Out of memory");
    set_client_id(self, img, img->client_id);
}

static Image *
img_by_client_number(const GraphicsManager *self, uint32_t number) {
    // get the newest image with the specified number
    Image *ans = NULL;
    iter_images(((GraphicsManager *)self)) {
        Image *img = i.data->val;
        if (img->client_number == number && (!ans || img->internal_id > ans->internal_id)) ans = img;
    }
    return ans;
}

static ImageRef *
ref_by_internal_id(const Image *img, id_type id) {
    ref_map_itr i = vt_get(&((Image *)img)->refs_by_internal_id, id);
    return vt_is_end(i) ? NULL : i.data->val;
}


static ImageRef *
ref_by_client_id(const Image *img, uint32_t id) {
    iter_refs((Image *)img) if (i.data->val->client_id == id) return i.data->val;
    return NULL;
}

static void
set_layers_dirty(GraphicsManager *self) {
    self->layers_dirty = true;
}

static image_map_itr
remove_image_itr(GraphicsManager *self, image_map_itr i) {
    const uint32_t client_id = i.data->val->client_id;
    if (client_id) vt_erase(&self->images_by_client_id, client_id);
    free_image(self, i.data->val);
    set_layers_dirty(self);
    return vt_erase_itr(&self->images_by_internal_id, i);
}

static void
remove_image(GraphicsManager *self, Image *img) {
    image_map_itr i = vt_get(&self->images_by_internal_id, img->internal_id);
    if (!vt_is_end(i)) remove_image_itr(self, i);
}

static void
remove_images(GraphicsManager *self, bool (*predicate)(Image *), id_type skip_image_internal_id) {
    for (image_map_itr i = vt_first(&self->images_by_internal_id); !vt_is_end(i);) {
        Image *img = i.data->val;
        if (img->internal_id != skip_image_internal_id && predicate(img)) i = remove_image_itr(self, i);
        else i = vt_next(i);
    }
}

void
grman_pause_rendering(GraphicsManager *self, GraphicsManager *dest) {
    make_window_context_current(dest->window_id);
    free_all_images(dest);
    dest->render_data.count = 0;
    dest->num_of_below_refs = 0;
    dest->num_of_negative_refs = 0;
    dest->num_of_positive_refs = 0;
    dest->num_of_indexed_refs = 0;
    dest->num_of_smooth_scroll_refs = 0;
    dest->last_num_layer_regions = 0;
    if (self == NULL) return;
    dest->window_id = self->window_id;
    dest->layers_dirty = true;
    // Copy the visible ref counts so that the decision on whether to render in
    // layers, which is made before the render data is rebuilt, is correct for
    // the first paused frame. See https://github.com/kovidgoyal/kitty/issues/10538
    dest->num_of_below_refs = self->num_of_below_refs;
    dest->num_of_negative_refs = self->num_of_negative_refs;
    dest->num_of_positive_refs = self->num_of_positive_refs;
    dest->last_scrolled_by = 0;
    dest->last_scroll_offset_lines = 0.0f;

    iter_images(self) {
        Image *clone = calloc(1, sizeof(Image)), *img = i.data->val;
        if (!clone) continue;
        memcpy(clone, img, sizeof(*clone));
        memset(&clone->refs_by_internal_id, 0, sizeof(clone->refs_by_internal_id));
        vt_init(&clone->refs_by_internal_id);
        clone->extra_frames = NULL;
        clone->frames_cache = NULL; // the paused graphics manager uses no disk cache
        iter_refs(img) {
            ImageRef *cr = malloc(sizeof(ImageRef));
            if (cr) {
                memcpy(cr, i.data->val, sizeof(*cr));
                vt_insert(&clone->refs_by_internal_id, cr->internal_id, cr);
            }
        }
        clone->texture = incref_texture_ref(img->texture);
        add_image(dest, clone);
    }
}

static int
cmp_uint32(const void *a, const void *b) {
    const uint32_t x = *(const uint32_t *)a, y = *(const uint32_t *)b;
    return x < y ? -1 : (x > y ? 1 : 0);
}

// Gives the images the client gave no id, which can only have been placed
// when they were transmitted, the ids with which the scrollback pager refers
// to them, see pager_client_id(). They are after the largest client id, in
// the order of their internal ids. An image keeps its id, so that a live
// pager, given more of the text later, refers to it with the same id, unless a
// client id given since is the same.
static void
assign_pager_ids(GraphicsManager *self) {
    size_t num_anonymous = 0, num_client_ids = 0;
    uint32_t max_client_id = 0;
    iter_images(self) {
        const Image *img = i.data->val;
        if (img->client_id) {
            num_client_ids++;
            max_client_id = MAX(max_client_id, img->client_id);
        } else num_anonymous++;
    }
    if (!num_anonymous) return;
    RAII_ALLOC(uint32_t, client_ids, malloc(MAX(num_client_ids, 1u) * sizeof(uint32_t)));
    RAII_ALLOC(Image *, anonymous, malloc(num_anonymous * sizeof(Image *)));
    if (!client_ids || !anonymous) fatal("Out of memory");
    size_t c = 0, a = 0;
    iter_images(self) {
        Image *img = i.data->val;
        if (img->client_id) client_ids[c++] = img->client_id;
        else anonymous[a++] = img;
    }
    if (c > 1) qsort(client_ids, c, sizeof(client_ids[0]), cmp_uint32);
#define id_lt(a, b) ((*a)->internal_id < (*b)->internal_id)
    if (a > 1) QSORT(Image *, anonymous, a, id_lt)
#undef id_lt
    self->pager_id_counter = MAX(self->pager_id_counter, (uint64_t)max_client_id);
    for (size_t k = 0; k < a; k++) {
        Image *img = anonymous[k];
        if (img->pager_id && !bsearch(&img->pager_id, client_ids, c, sizeof(client_ids[0]), cmp_uint32)) continue;
        img->pager_id = self->pager_id_counter < UINT32_MAX ? (uint32_t)++self->pager_id_counter : 0;
    }
}

// The client id with which the scrollback pager refers to an image, see
// grman_copy_images_for_pager(), after assign_pager_ids(). Zero if there is no such id.
static uint32_t
pager_client_id(const Image *img) {
    return img->client_id ? img->client_id : img->pager_id;
}

// Copies the images of self to dest, for the scrollback pager. With
// only_placed, the images of a window that are placed, which are copied to a
// graphics manager of their own when the text of the scrollback is written,
// so that the copies are those the text places, whatever the window does
// before the pager is ready. Then all the images of that graphics manager are
// copied to the one the pager uses, when it is ready. Their placements are not
// copied, the pager places them as it scrolls, referring to them by
// pager_client_id(), which the copies keep. Neither the data of their frames
// nor the GPU texture is copied: the frames are shared in the disk cache with
// disk_cache_alias(), so the copies cost next to nothing and stay valid when
// self deletes the images, after which they no longer count in the size of
// the cache of self, see cache_size(). The copies are not animated, and keep showing the
// texture they share, as uploading to a shared texture replaces it, see
// upload_to_gpu(). With only_new, the images that dest has copies of
// already are not copied again, as the text of a live pager places more
// images, an image that replaced one with the same client id replaces its
// copy. A copy keeps the data_id of the image, which an image transmitted
// again gets a new one of, so it tells which data it is a copy of. The
// texture does not, as an animated image gets a new one when its frame
// changes while it is shared with a copy, see upload_to_gpu().
void
grman_copy_images_for_pager(GraphicsManager *self, GraphicsManager *dest, bool only_placed, bool only_new) {
    assign_pager_ids(self);
    iter_images(self) {
        Image *img = i.data->val;
        const uint32_t client_id = pager_client_id(img);
        if (!img->root_frame_data_loaded || (only_placed && !vt_size(&img->refs_by_internal_id)) || !client_id) continue;
        Image *existing = img_by_client_id(dest, client_id);
        // dest has a copy of it with the id the text refers to it with
        if (only_new && existing && existing->data_id == img->data_id) continue;
        Image *clone = calloc(1, sizeof(Image));
        if (!clone) fatal("Out of memory");
        memcpy(clone, img, sizeof(*clone));
        clone->internal_id = next_id(&dest->image_id_counter);
        clone->client_id = client_id;
        clone->pager_id = 0;
        clone->handle = 0;
        clone->unverified_medium = 0; // the program that placed the copy did not transmit it
        clone->client_number = 0;
        clone->ref_id_counter = 0;
        clone->is_drawn = false;
        clone->animation_state = ANIMATION_STOPPED;
        memset(&clone->refs_by_internal_id, 0, sizeof(clone->refs_by_internal_id));
        vt_init(&clone->refs_by_internal_id);
        clone->extra_frames = NULL;
        clone->extra_framecnt = 0;
        if (img->extra_framecnt) {
            clone->extra_frames = malloc(img->extra_framecnt * sizeof(Frame));
            if (!clone->extra_frames) fatal("Out of memory");
            memcpy(clone->extra_frames, img->extra_frames, img->extra_framecnt * sizeof(Frame));
            clone->extra_framecnt = img->extra_framecnt;
        }
        // The frames stay in the disk cache they are in, under keys of dest
        PyObject *cache = cache_of_image(self, img);
        clone->frames_cache = Py_NewRef(cache);
        bool ok = true;
        for (size_t f = 0; ok && f <= img->extra_framecnt; f++) {
            const uint32_t frame_id = f ? img->extra_frames[f - 1].id : img->root_frame.id;
            char key[CACHE_KEY_BUFFER_SIZE], alias[CACHE_KEY_BUFFER_SIZE];
            ok = disk_cache_alias(cache, key, cache_key(self, img, frame_id, key), alias, cache_key(dest, clone, frame_id, alias));
        }
        if (!ok) {
            clone->texture = NULL;
            if (PyErr_Occurred()) PyErr_Print();
            clone->used_storage = 0; // it was never added to that of dest
            free_image(dest, clone);
            continue;
        }
        clone->texture = incref_texture_ref(img->texture);
        // the copy replaces the image of dest with the id, as transmitting an image with it would
        if (existing) remove_image(dest, existing);
        add_image(dest, clone);
        dest->used_storage += clone->used_storage;
    }
}

// Loading image data {{{

static bool
trim_predicate(Image *img) {
    return !img->root_frame_data_loaded || !vt_size(&img->refs_by_internal_id);
}

static void
apply_storage_quota(GraphicsManager *self, size_t storage_limit, id_type currently_added_image_internal_id) {
    // First remove unreferenced images, even if they have an id
    remove_images(self, trim_predicate, currently_added_image_internal_id);
    if (self->used_storage < storage_limit) return;
    size_t num_images = vt_size(&self->images_by_internal_id);
    RAII_ALLOC(Image *, sorted, malloc(num_images * sizeof(Image *)));
    if (!sorted) fatal("Out of memory");
    Image **p = sorted;
    iter_images(self) { *p++ = i.data->val; }
#define transient_or_older_first(a, b) \
    ((*a)->root_frame.transient != (*b)->root_frame.transient ? (*a)->root_frame.transient > (*b)->root_frame.transient : (*a)->atime < (*b)->atime)
    QSORT(Image *, sorted, num_images, transient_or_older_first);
#undef transient_or_older_first

    for (p = sorted; self->used_storage > storage_limit && num_images; p++, num_images--) remove_image(self, *p);
    if (!num_images || !vt_size(&self->images_by_internal_id)) self->used_storage = 0; // sanity check
}

static char command_response[512] = {0};

static void
set_command_failed_response(const char *code, const char *fmt, ...) {
    va_list args;
    va_start(args, fmt);
    const size_t sz = sizeof(command_response) / sizeof(command_response[0]);
    const int num = snprintf(command_response, sz, "%s:", code);
    vsnprintf(command_response + num, sz - num, fmt, args);
    va_end(args);
}

// Decode formats {{{
#define ABRT(code, ...)                                  \
    {                                                    \
        set_command_failed_response(#code, __VA_ARGS__); \
        goto err;                                        \
    }

// Reading an image file can fail for many different reasons: the file does
// not exist, it is not readable, it is of the wrong type, it is smaller than
// the client claimed, etc. The client can be a program running on a remote
// machine over SSH or a sandboxed process, so telling it which of these
// happened lets it probe the filesystem for the existence, type and size of
// files it has no business knowing anything about. So all such failures are
// answered back with one identical, information free, error and the actual
// reason is written to the kitty log, which only the local user can see.
#define IMAGE_FILE_ERROR_CODE "EBADF"
#define IMAGE_FILE_ERROR_MSG "Failed to read image file"
#define FAIL_IMAGE_FILE(...)                                                            \
    {                                                                                   \
        log_error(__VA_ARGS__);                                                         \
        set_command_failed_response(IMAGE_FILE_ERROR_CODE, "%s", IMAGE_FILE_ERROR_MSG); \
    }
// As above but for use in functions that clean up via a goto err; label.
#define FABRT(...)                    \
    {                                 \
        FAIL_IMAGE_FILE(__VA_ARGS__); \
        goto err;                     \
    }

#ifdef __APPLE__
// On macOS POSIX shared memory objects cannot be read() from, they can only be
// accessed via mmap(). Unlike with regular files, there is no risk of SIGBUS
// from a client shrinking the object while we copy from it, since macOS does
// not allow shared memory objects to be resized once created.
static bool
copy_from_shm(GraphicsManager *self, int fd, size_t sz, off_t offset) {
    LoadData *ld = &self->currently_loading;
    if (!sz) return true; // mmap() of a zero sized region fails
    const off_t page_start = offset - (offset % sysconf(_SC_PAGESIZE));
    const size_t delta = (size_t)(offset - page_start), map_sz = sz + delta;
    void *addr = mmap(0, map_sz, PROT_READ, MAP_SHARED, fd, page_start);
    if (addr == MAP_FAILED)
        FABRT("Failed to map shm object fd: %d at offset: %zd with size: %zu with error: [%d] %s", fd, (ssize_t)page_start, map_sz, errno, strerror(errno));
    memcpy(ld->buf, (uint8_t *)addr + delta, sz);
    munmap(addr, map_sz);
    ld->buf_used = sz;
    return true;
err:
    return false;
}
#endif

static bool
read_img_file(GraphicsManager *self, int fd, size_t sz, off_t offset, size_t max_to_read, bool is_shm) {
    LoadData *ld = &self->currently_loading;
    struct stat s;
    if (fstat(fd, &s) != 0) FABRT("Failed to fstat() the fd: %d file with error: [%d] %s", fd, errno, strerror(errno));
    // The graphics protocol specification mandates that only regular files be
    // read. Reading from FIFOs/devices/etc. can block forever or have
    // side-effects. POSIX shared memory fds on macOS do not report as regular
    // files via fstat(), so skip this check for them. Elsewhere shared memory
    // objects are regular files, or are reported as such.
#ifdef __APPLE__
    const bool must_be_regular = !is_shm;
#else
    (void)is_shm;
    const bool must_be_regular = true;
#endif
    if (must_be_regular && !S_ISREG(s.st_mode)) FABRT("The image file with fd: %d is not a regular file", fd);
    const size_t available = offset < s.st_size ? (size_t)(s.st_size - offset) : 0;
    // Asking for more than there is tells the program the size as well, when
    // the data is an image whatever its size, as with PNG
    const bool asked_for_too_much = sz > available;
    if (!sz) sz = available;
    if (sz > max_to_read) sz = max_to_read;
    self->unverified.partial_read = available > sz || asked_for_too_much;
    free(ld->buf);
    // Note that for files the data is copied rather than mmap()ed as the
    // client is free to truncate the file at any time, which would cause
    // SIGBUS when reading from a mapping of it. With read() a truncated file
    // simply results in a short read, which is reported as insufficient data
    // by the caller.
    ld->buf = malloc(sz ? sz : 1);
    if (!ld->buf) FABRT("Out of memory allocating %zu bytes to read image file", sz);
    ld->buf_capacity = sz;
    ld->buf_used = 0;
#ifdef __APPLE__
    // Copying more than the shared memory object contains would read past its
    // end, a smaller object is reported as insufficient data by the caller.
    if (is_shm) {
        if (!copy_from_shm(self, fd, MIN(sz, available), offset)) goto err;
    } else
#endif
    {
        while (ld->buf_used < sz) {
            ssize_t n = pread(fd, ld->buf + ld->buf_used, sz - ld->buf_used, offset + (off_t)ld->buf_used);
            if (n < 0) {
                if (errno == EINTR) continue;
                FABRT("Failed to read from image file fd: %d with error: [%d] %s", fd, errno, strerror(errno));
            }
            if (!n) break; // EOF, the file is smaller than expected, reported as insufficient data by the caller
            ld->buf_used += n;
        }
    }
    return true;
err:
    // Discard any partially read data, the caller is not guaranteed to call
    // free_load_data() on failure.
    free(ld->buf);
    ld->buf = NULL;
    ld->buf_capacity = 0;
    ld->buf_used = 0;
    return false;
}


static const char *
zlib_strerror(int ret) {
#define Z(x) \
    case x: return #x;
    static char buf[128];
    switch (ret) {
        case Z_ERRNO: return strerror(errno);
        default:
            snprintf(buf, sizeof(buf) / sizeof(buf[0]), "Unknown error: %d", ret);
            return buf;
            Z(Z_STREAM_ERROR);
            Z(Z_DATA_ERROR);
            Z(Z_MEM_ERROR);
            Z(Z_BUF_ERROR);
            Z(Z_VERSION_ERROR);
    }
#undef Z
}

static bool
inflate_zlib(LoadData *load_data, uint8_t *buf, size_t bufsz) {
    bool ok = false;
    z_stream z;
    uint8_t *decompressed = malloc(load_data->data_sz);
    if (decompressed == NULL) fatal("Out of memory allocating decompression buffer");
    z.zalloc = Z_NULL;
    z.zfree = Z_NULL;
    z.opaque = Z_NULL;
    z.avail_in = bufsz;
    z.next_in = (Bytef *)buf;
    z.avail_out = load_data->data_sz;
    z.next_out = decompressed;
    int ret;
    if ((ret = inflateInit(&z)) != Z_OK) ABRT(ENOMEM, "Failed to initialize inflate with error: %s", zlib_strerror(ret));
    if ((ret = inflate(&z, Z_FINISH)) != Z_STREAM_END) ABRT(EINVAL, "Failed to inflate image data with error: %s", zlib_strerror(ret));
    if (z.avail_out) ABRT(EINVAL, "Image data size post inflation does not match expected size");
    free_load_data(load_data);
    load_data->buf_capacity = load_data->data_sz;
    load_data->buf = decompressed;
    load_data->buf_used = load_data->data_sz;
    ok = true;
err:
    inflateEnd(&z);
    if (!ok) free(decompressed);
    return ok;
}

// Reverses the planar filter of o=p, see Filter() in tools/pixelzstd/filter.go.
// planes has the h rows of w pixels of one channel after the other and is
// modified, out receives the interleaved pixels.
static void
planar_unfilter(uint8_t *restrict planes, uint8_t *restrict out, const size_t w, const size_t h, const unsigned channels) {
    const size_t sz = w * h;
    for (unsigned c = 0; c < channels; c++) {
        uint8_t *q = planes + c * sz;
        for (size_t i = w; i < sz; i++) q[i] += q[i - w];
    }
    const uint8_t *restrict r = planes, *restrict g = planes + sz, *restrict b = planes + 2 * sz;
    if (channels == 4) {
        const uint8_t *restrict a = planes + 3 * sz;
        for (size_t i = 0; i < sz; i++) {
            out[4 * i] = r[i] + g[i];
            out[4 * i + 1] = g[i];
            out[4 * i + 2] = b[i] + g[i];
            out[4 * i + 3] = a[i];
        }
    } else {
        for (size_t i = 0; i < sz; i++) {
            out[3 * i] = r[i] + g[i];
            out[3 * i + 1] = g[i];
            out[3 * i + 2] = b[i] + g[i];
        }
    }
}

// Decompress the data that was loaded, which must be exactly data_sz bytes long,
// for o=s and o=p
static bool
inflate_zstd(LoadData *load_data, const uint8_t *buf, size_t bufsz, const bool is_planar) {
    const size_t sz = load_data->data_sz;
    uint8_t *decompressed = malloc(sz), *planes = is_planar ? malloc(sz) : NULL;
    if (!decompressed || (is_planar && !planes)) fatal("Out of memory allocating decompression buffer");
    bool ok = false;
    const size_t n = ZSTD_decompress(is_planar ? planes : decompressed, sz, buf, bufsz);
    if (ZSTD_isError(n)) ABRT(EINVAL, "Failed to decompress image data with error: %s", ZSTD_getErrorName(n));
    if (n != sz) ABRT(EINVAL, "Image data size post decompression does not match expected size");
    if (is_planar) planar_unfilter(planes, decompressed, load_data->width, load_data->height, load_data->is_opaque ? 3 : 4);
    free_load_data(load_data);
    load_data->buf_capacity = sz;
    load_data->buf = decompressed;
    load_data->buf_used = sz;
    ok = true;
err:
    free(planes);
    if (!ok) free(decompressed);
    return ok;
}

static void
png_error_handler(png_read_data *d UNUSED, const char *code, const char *msg) {
    set_command_failed_response(code, "%s", msg);
}

static bool
inflate_png(LoadData *load_data, uint8_t *buf, size_t bufsz) {
    png_read_data d = {.err_handler = png_error_handler};
    inflate_png_inner(&d, buf, bufsz, MAX_IMAGE_DIMENSION);
    if (d.ok) {
        free_load_data(load_data);
        load_data->buf = d.decompressed;
        load_data->buf_capacity = d.sz;
        load_data->buf_used = d.sz;
        load_data->data_sz = d.sz;
        load_data->width = d.width;
        load_data->height = d.height;
    } else free(d.decompressed);
    free(d.row_pointers);
    return d.ok;
}
#undef ABRT
// }}}

static bool
add_trim_predicate(Image *img) {
    return !img->root_frame_data_loaded || (!img->client_id && !vt_size(&img->refs_by_internal_id));
}

static void
print_png_read_error(png_read_data *d, const char *code, const char *msg) {
    if (d->error.used >= d->error.capacity) {
        size_t cap = MAX(2 * d->error.capacity, 1024 + d->error.used);
        d->error.buf = realloc(d->error.buf, cap);
        if (!d->error.buf) return;
        d->error.capacity = cap;
    }
    d->error.used += snprintf(d->error.buf + d->error.used, d->error.capacity - d->error.used, "%s: %s ", code, msg);
}

bool
png_from_data(void *png_data, size_t png_data_sz, const char *path_for_error_messages, uint8_t **data, unsigned int *width, unsigned int *height, size_t *sz) {
    png_read_data d = {.err_handler = print_png_read_error};
    inflate_png_inner(&d, png_data, png_data_sz, MAX_IMAGE_DIMENSION);
    if (!d.ok) {
        log_error("Failed to decode PNG image at: %s with error: %s", path_for_error_messages, d.error.used > 0 ? d.error.buf : "");
        free(d.decompressed);
        free(d.row_pointers);
        free(d.error.buf);
        return false;
    }
    *data = d.decompressed;
    free(d.row_pointers);
    free(d.error.buf);
    *sz = d.sz;
    *height = d.height;
    *width = d.width;
    return true;
}

bool
png_from_file_pointer(FILE *fp, const char *path_for_error_messages, uint8_t **data, unsigned int *width, unsigned int *height, size_t *sz) {
    size_t capacity = 16 * 1024, pos = 0;
    unsigned char *buf = malloc(capacity);
    if (!buf) {
        log_error("Out of memory reading PNG file at: %s", path_for_error_messages);
        return false;
    }
    while (!feof(fp)) {
        if (capacity - pos < 1024) {
            capacity *= 2;
            unsigned char *new_buf = realloc(buf, capacity);
            if (!new_buf) {
                free(buf);
                log_error("Out of memory reading PNG file at: %s", path_for_error_messages);
                return false;
            }
            buf = new_buf;
        }
        pos += fread(buf + pos, sizeof(char), capacity - pos, fp);
        int saved_errno = errno;
        if (ferror(fp) && saved_errno != EINTR) {
            log_error("Failed while reading from file: %s with error: %s", path_for_error_messages, strerror(saved_errno));
            free(buf);
            return false;
        }
    }
    bool ret = png_from_data(buf, pos, path_for_error_messages, data, width, height, sz);
    free(buf);
    return ret;
}

bool
png_path_to_bitmap(const char *path, uint8_t **data, unsigned int *width, unsigned int *height, size_t *sz) {
    FILE *fp = fopen(path, "r");
    if (fp == NULL) {
        log_error("The PNG image: %s could not be opened with error: %s", path, strerror(errno));
        return false;
    }
    bool ret = png_from_file_pointer(fp, path, data, width, height, sz);
    fclose(fp);
    fp = NULL;
    return ret;
}

bool
image_path_to_bitmap(const char *path, uint8_t **data, unsigned int *width, unsigned int *height, size_t *sz) {
    *data = NULL;
    *sz = 0;
    *width = 0;
    *height = 0;
    RAII_PyObject(module, PyImport_ImportModule("kitty.render_cache"));
#define fail_on_python_error                                                           \
    {                                                                                  \
        log_error("Failed to convert image at %s to bitmap with python error:", path); \
        PyErr_Print();                                                                 \
        return false;                                                                  \
    }
    if (!module) fail_on_python_error;
    RAII_PyObject(irc, PyObject_GetAttrString(module, "default_image_render_cache"));
    if (!irc) fail_on_python_error;
    RAII_PyObject(ret, PyObject_CallFunction(irc, "s", path));
    if (!ret) fail_on_python_error;
    size_t w = PyLong_AsSize_t(PyTuple_GET_ITEM(ret, 0));
    size_t h = PyLong_AsSize_t(PyTuple_GET_ITEM(ret, 1));
    int fd = PyLong_AsLong(PyTuple_GET_ITEM(ret, 2));
#undef fail_on_python_error
    size_t data_size = 8 + w * h * 4;
    *data = mmap(NULL, data_size, PROT_READ, MAP_PRIVATE, fd, 0);
    int saved_errno = errno;
    safe_close(fd, __FILE__, __LINE__);
    if (*data == MAP_FAILED) {
        log_error("Failed to mmap bitmap data for image at %s with error: %s", path, strerror(saved_errno));
        return false;
    }
    *sz = data_size;
    *width = w;
    *height = h;
    return true;
}

static Image *
find_or_create_image(GraphicsManager *self, uint32_t id, bool *existing) {
    if (id) {
        Image *img = img_by_client_id(self, id);
        if (img) {
            *existing = true;
            return img;
        }
    }
    *existing = false;
    Image *ans = calloc(1, sizeof(Image));
    if (!ans) fatal("Out of memory allocating Image object");
    ans->internal_id = next_id(&self->image_id_counter);
    ans->texture = new_texture_ref();
    ans->client_id = id;
    vt_init(&ans->refs_by_internal_id);
    add_image(self, ans);
    return ans;
}

static uint32_t
get_free_client_id(const GraphicsManager *self) {
    size_t num_images = vt_size(&((GraphicsManager *)self)->images_by_internal_id);
    if (!num_images) return 1;
    RAII_ALLOC(uint32_t, client_ids, malloc(num_images * sizeof(uint32_t)));
    if (!client_ids) fatal("Out of memory");
    size_t count = 0;
    iter_images((GraphicsManager *)self) {
        Image *img = i.data->val;
        if (img->client_id) client_ids[count++] = img->client_id;
    }
    if (!count) return 1;
#define int_lt(a, b) ((*a) < (*b))
    QSORT(uint32_t, client_ids, count, int_lt)
#undef int_lt
    uint32_t prev_id = 0, ans = 1;
    for (size_t i = 0; i < count; i++) {
        if (client_ids[i] == prev_id) continue;
        prev_id = client_ids[i];
        if (client_ids[i] != ans) break;
        ans = client_ids[i] + 1;
    }
    return ans;
}

#define ABRT(code, ...)                                                 \
    {                                                                   \
        set_command_failed_response(code, __VA_ARGS__);                 \
        self->currently_loading.loading_completed_successfully = false; \
        free_load_data(&self->currently_loading);                       \
        return NULL;                                                    \
    }

#define MAX_DATA_SZ (4u * 100000000u)
enum FORMATS { INDEXED = 8, INDEXED_ALPHA = 16, RGB = 24, RGBA = 32, PNG = 100 };

static bool
is_file_transmission(const unsigned char transmission_type) {
    switch (transmission_type) {
        case 'f':
        case 'F':
        case 't':
        case 'T':
        case 's':
        case 'S': return true;
        default: return false;
    }
}

static bool
is_shm_transmission(const unsigned char transmission_type) {
    return transmission_type == 's' || transmission_type == 'S';
}

static bool
is_temp_file_transmission(const unsigned char transmission_type) {
    return transmission_type == 't' || transmission_type == 'T';
}

// Whether the file or object starts with a token that the program has to send
static bool
has_token(const unsigned char transmission_type) {
    return transmission_type == 'T' || transmission_type == 'S';
}

// The transmission medium used by the program for this command, if it is one that
// does not need proof that the program can access the data, otherwise zero
static unsigned char
unverified_medium(const GraphicsCommand *g) {
    const unsigned char medium = g->handle_verb == 'f' ? g->original_medium : g->transmission_type;
    return medium == 'f' || medium == 't' || medium == 's' ? medium : 0;
}

// Whether errors that depend on the data must be reported with the generic image
// file error: it was read from a file, by kitty or by the daemon of a domain,
// which sends it with the f private command.
static bool
hides_data_errors(const GraphicsCommand *g) {
    return is_file_transmission(g->transmission_type) || g->handle_verb == 'f';
}

// Ask the boss if path is allowed to be read. This is deliberately based on
// the path alone, so that it can be answered before the file is opened.
static bool
is_ok_to_read_image_path(const char *path) {
    if (!global_state.boss) return true;
    RAII_PyObject(ret, PyObject_CallMethod(global_state.boss, "is_ok_to_read_image_path", "s", path));
    if (!ret) {
        PyErr_Print();
        return false;
    }
    return ret == Py_True;
}

// Ask the boss if the already opened file at path is allowed to be read.
static bool
is_ok_to_read_image_fd(const char *path, int fd) {
    if (!global_state.boss) return true;
    RAII_PyObject(ret, PyObject_CallMethod(global_state.boss, "is_ok_to_read_image_file", "si", path, fd));
    if (!ret) {
        PyErr_Print();
        return false;
    }
    return ret == Py_True;
}

// Temporary files are removed after reading, so unlike other files only those
// that can be removed are read. This is part of the protocol and not a policy of
// the application. Checking the path and opening is one operation, as the path
// could be changed in between. Returns a file descriptor or -1.
static int
open_temp_image_file(const char *path) {
    RAII_PyObject(utils, PyImport_ImportModule("kitty.utils"));
    if (utils) {
        RAII_PyObject(ret, PyObject_CallMethod(utils, "open_temp_image_file", "s", path));
        if (ret) {
            const long fd = PyLong_AsLong(ret);
            if (!PyErr_Occurred()) return (int)fd;
        }
    }
    PyErr_Print();
    return -1;
}

static void
delete_temp_image_file(const char *path) {
    RAII_PyObject(utils, PyImport_ImportModule("kitty.utils"));
    if (utils) {
        RAII_PyObject(ret, PyObject_CallMethod(utils, "delete_temp_image_file", "s", path));
        if (ret) return;
    }
    PyErr_Print();
}

// Open the POSIX shared memory object name for reading. Where shared memory
// objects are files, opening one must not block if it is a FIFO and the name
// must not be able to refer to files outside the shared memory directory.
static int
open_shm_for_reading(const char *name) {
#if defined(__OpenBSD__)
    // shm_open() refuses O_NONBLOCK, so open the file it would, with the
    // checks it does, see lib/libc/gen/shm_open.c in OpenBSD. The name is
    // hashed, so it cannot refer to other files.
    char digest[SHA256_DIGEST_STRING_LENGTH], path[5 + SHA256_DIGEST_STRING_LENGTH + 4];
    SHA256Data((const uint8_t *)name, strlen(name), digest);
    snprintf(path, sizeof(path), "/tmp/%s.shm", digest);
    int fd = safe_open(path, O_RDONLY | O_NONBLOCK | O_NOFOLLOW | O_CLOEXEC, 0);
    if (fd == -1) return -1;
    struct stat sb;
    if (fstat(fd, &sb) != 0 || !S_ISREG(sb.st_mode) || sb.st_uid != geteuid()) {
        safe_close(fd, __FILE__, __LINE__);
        errno = EINVAL;
        return -1;
    }
    return fd;
#else
#if defined(__DragonFly__)
    // shm_open() opens the name relative to its directory, following
    // symlinks and .. so the name must be a single component, see
    // lib/libc/gen/posixshm.c in DragonFly
    const char *base = name;
    while (*base == '/') base++;
    if (!*base || strchr(base, '/') || strcmp(base, ".") == 0 || strcmp(base, "..") == 0) {
        errno = EINVAL;
        return -1;
    }
    const int flags = O_RDONLY | O_NONBLOCK | O_NOFOLLOW;
#elif defined(__linux__) || defined(__NetBSD__)
    // Shared memory objects are files, in /dev/shm and /var/shm, and the libc
    // passes the flags on to open(). The libc refuses names with slashes or
    // dot components (glibc, musl) or with slashes (NetBSD)
    const int flags = O_RDONLY | O_NONBLOCK;
#else
    // Shared memory objects are not files (macOS, FreeBSD)
    const int flags = O_RDONLY;
#endif
    return safe_shm_open(name, flags, 0);
#endif
}

// The size of the metadata, size:mtime:ctime:file_id: at the start of the payload
// of t=F, after which come the system id and the path. Zero if the payload does not have it.
static size_t
file_metadata_size(const char *payload) {
    const char *p = payload;
    for (unsigned i = 0; i < 4; i++, p++) {
        if (!(p = strchr(p, ':'))) return 0;
    }
    return p - payload;
}

// The size of a system id, a hex encoded SHA-256 HMAC, see system_id() in machine_id.py
#define SYSTEM_ID_SIZE 64u

// Whether payload starts with the system id of this computer, followed by a
// colon. False if this computer does not have one. The time taken does not
// depend on how much of it matches.
static bool
system_id_matches(const char *payload) {
    static char expected[SYSTEM_ID_SIZE + 1] = {0};
    if (!expected[0]) {
        RAII_PyObject(module, PyImport_ImportModule("kitty.machine_id"));
        RAII_PyObject(ret, module ? PyObject_CallMethod(module, "system_id", NULL) : NULL);
        const char *sid = ret ? PyUnicode_AsUTF8(ret) : NULL;
        if (!sid) {
            PyErr_Print();
            return false;
        }
        if (strlen(sid) != SYSTEM_ID_SIZE) return false;
        memcpy(expected, sid, SYSTEM_ID_SIZE);
    }
    if (strnlen(payload, SYSTEM_ID_SIZE + 1) <= SYSTEM_ID_SIZE || payload[SYSTEM_ID_SIZE] != ':') return false;
    uint8_t difference = 0;
    for (size_t i = 0; i < SYSTEM_ID_SIZE; i++) difference |= (uint8_t)(payload[i] ^ expected[i]);
    return difference == 0;
}

static bool
timespec_to_ns(const struct timespec t, long long *ans) {
    return !__builtin_mul_overflow((long long)t.tv_sec, 1000000000ll, ans) && !__builtin_add_overflow(*ans, (long long)t.tv_nsec, ans);
}

// Whether the metadata sent by the program is that of the file. It has to match
// exactly, so it is compared as text.
static bool
file_metadata_matches(const struct stat *s, const char *metadata, size_t metadata_sz) {
    if (!S_ISREG(s->st_mode)) return false;
#ifdef __APPLE__
    const struct timespec mtime = s->st_mtimespec, ctime_ = s->st_ctimespec;
#else
    const struct timespec mtime = s->st_mtim, ctime_ = s->st_ctim;
#endif
    long long mtime_ns, ctime_ns;
    if (!timespec_to_ns(mtime, &mtime_ns) || !timespec_to_ns(ctime_, &ctime_ns)) return false;
    // Zero means not available, such values are too easy to guess
    if (!ctime_ns || !s->st_ino) return false;
    char expected[128];
    const int n =
        snprintf(expected, sizeof(expected), "%llu:%lld:%lld:%llu:", (unsigned long long)s->st_size, mtime_ns, ctime_ns, (unsigned long long)s->st_ino);
    return n > 0 && (size_t)n == metadata_sz && memcmp(expected, metadata, metadata_sz) == 0;
}

// The files of t=T and the shared memory objects of t=S start with a header of
// this, padded with NUL bytes to TOKEN_MARKER_SIZE, followed by the token. The
// data comes after it, at a multiple of 64 bytes.
#define TOKEN_MARKER "tty-graphics-protocol"
#define TOKEN_MARKER_SIZE 48u
#define TOKEN_SIZE 16u
#define TOKEN_HEADER_SIZE (TOKEN_MARKER_SIZE + TOKEN_SIZE)

// The size of the token: at the start of the payload of t=T and t=S, after which
// comes the path or name. Zero if the payload does not have it. Writes the header
// that the file or object must start with to header.
static size_t
token_prefix_size(const char *payload, uint8_t header[TOKEN_HEADER_SIZE]) {
    memset(header, 0, TOKEN_HEADER_SIZE);
    memcpy(header, TOKEN_MARKER, sizeof(TOKEN_MARKER) - 1);
    for (size_t i = 0; i < 2 * TOKEN_SIZE; i++) {
        const char c = payload[i];
        uint8_t nibble;
        if ('0' <= c && c <= '9') nibble = c - '0';
        else if ('a' <= c && c <= 'f') nibble = c - 'a' + 10;
        else return 0;
        uint8_t *dest = header + TOKEN_MARKER_SIZE + i / 2;
        *dest = i & 1 ? *dest | nibble : nibble << 4;
    }
    return payload[2 * TOKEN_SIZE] == ':' ? 2 * TOKEN_SIZE + 1 : 0;
}

// Whether the open file or shared memory object starts with header. Nothing else
// in it is read. The time taken does not depend on how much of the header matches.
static bool
token_header_matches(int fd, const uint8_t header[TOKEN_HEADER_SIZE], bool is_shm) {
    struct stat s;
    if (fstat(fd, &s) != 0 || s.st_size < (off_t)TOKEN_HEADER_SIZE) return false;
    uint8_t actual[TOKEN_HEADER_SIZE];
#ifdef __APPLE__
    // shm objects cannot be read() from and do not report as regular files
    if (is_shm) {
        void *addr = mmap(0, TOKEN_HEADER_SIZE, PROT_READ, MAP_SHARED, fd, 0);
        if (addr == MAP_FAILED) return false;
        memcpy(actual, addr, TOKEN_HEADER_SIZE);
        munmap(addr, TOKEN_HEADER_SIZE);
    } else
#else
    (void)is_shm;
#endif
    {
        if (!S_ISREG(s.st_mode)) return false;
        size_t done = 0;
        while (done < TOKEN_HEADER_SIZE) {
            ssize_t n = pread(fd, actual + done, TOKEN_HEADER_SIZE - done, done);
            if (n < 0 && errno == EINTR) continue;
            if (n <= 0) return false;
            done += n;
        }
    }
    uint8_t difference = 0;
    for (size_t i = 0; i < TOKEN_HEADER_SIZE; i++) difference |= actual[i] ^ header[i];
    return difference == 0;
}

// Read image data from a file or a POSIX shared memory object. The fd is
// closed on all code paths, not just the successful one, otherwise a client
// can exhaust the process wide file descriptor limit, taking down the entire
// kitty process with it, simply by asking for files it is not allowed to read.
static bool
load_image_data_from_file(
    GraphicsManager *self,
    const GraphicsCommand *g,
    const unsigned char transmission_type,
    const char *fname,
    const char *metadata,
    const size_t metadata_sz,
    const uint8_t *token_header,
    const size_t max_to_read,
    bool *may_remove) {
    const bool is_shm = is_shm_transmission(transmission_type);
    struct stat s;
    int fd;
    *may_remove = false;
    if (is_shm) {
        // Names without a leading slash are allowed, as, for example, macOS
        // sandboxed applications can only use names of the form group-id/name
        fd = open_shm_for_reading(fname);
    } else {
        // The policy check has to happen before the file is opened. Merely
        // opening a file can have side-effects and whether the open succeeds
        // or not tells the client if the file exists, which it must not be
        // able to discover for files it is not allowed to read.
        if (!is_ok_to_read_image_path(fname)) {
            FAIL_IMAGE_FILE("Refusing to read image file: %s as permission was denied", fname);
            return false;
        }
        // The metadata is also checked before opening, so that without it files
        // are not opened and the time taken does not depend much on whether they exist
        if (transmission_type == 'F' && (stat(fname, &s) != 0 || !file_metadata_matches(&s, metadata, metadata_sz))) {
            FAIL_IMAGE_FILE("Refusing to read image file: %s as its metadata does not match", fname);
            return false;
        }
        if (is_temp_file_transmission(transmission_type)) fd = open_temp_image_file(fname);
        else fd = safe_open(fname, O_CLOEXEC | O_RDONLY | O_NONBLOCK, 0); // O_NONBLOCK so that opening a FIFO pipe does not block
    }
    if (fd == -1) {
        FAIL_IMAGE_FILE("Failed to open file for graphics transmission: %s with error: [%d] %s", fname, errno, strerror(errno));
        return false;
    }
    // Without proof that the program has access to them, temporary files and
    // shared memory objects are removed even if nothing else succeeds
    *may_remove = transmission_type == 't' || transmission_type == 's';
    bool ok;
    // Check again now that the file is open, since fname could have been
    // pointed at a different file in between the check above and the open().
    if (!is_shm && !is_ok_to_read_image_fd(fname, fd)) {
        FAIL_IMAGE_FILE("Refusing to read image file: %s as permission was denied", fname);
        ok = false;
    } else if (transmission_type == 'F' && (fstat(fd, &s) != 0 || !file_metadata_matches(&s, metadata, metadata_sz))) {
        FAIL_IMAGE_FILE("Refusing to read image file: %s as its metadata does not match", fname);
        ok = false;
    } else if (has_token(transmission_type) && !token_header_matches(fd, token_header, is_shm)) {
        FAIL_IMAGE_FILE("Refusing to read: %s as its token does not match", fname);
        ok = false;
    } else {
        *may_remove = true;
        // the offset is from the end of the header
        const off_t offset = (off_t)g->data_offset + (has_token(transmission_type) ? TOKEN_HEADER_SIZE : 0);
        ok = read_img_file(self, fd, g->data_sz, offset, max_to_read, is_shm);
    }
    safe_close(fd, __FILE__, __LINE__);
    return ok;
}

static Image *
load_image_data(
    GraphicsManager *self, Image *img, const GraphicsCommand *g, const unsigned char transmission_type, const uint32_t data_fmt, const uint8_t *payload) {
    static char fname[2056 + SYSTEM_ID_SIZE] = {0}; // the name of t=F comes after a system id
    LoadData *load_data = &self->currently_loading;

    const unsigned char medium = unverified_medium(g);
    if (medium && OPT(harden_graphics_protocol).block) {
        // Refused without looking at the payload, so this tells the program
        // nothing about the file and nothing is opened or removed. Not logged,
        // as programs use queries to find out what is supported.
        self->unverified.refused = medium;
        ABRT("EPERM", "The transmission medium t=%c is disabled, use t=%c", medium, medium - 'a' + 'A');
    }
    if (medium && self->unverified.limit->blocked) {
        // Also without using the payload or the data. The errors are those of
        // a file that does not exist, so that the responses say nothing.
        if (is_file_transmission(transmission_type) && g->payload_sz > 2048) ABRT("EINVAL", "Filename too long");
        ABRT(IMAGE_FILE_ERROR_CODE, "%s", IMAGE_FILE_ERROR_MSG);
    }
    switch (transmission_type) {
        case 'd': // direct
            if (g->handle_verb == 'b') {
                // initialize_load_data() allocated all of it, zeroed
                load_data->buf_used = load_data->data_sz;
                load_data->loading_completed_successfully = true;
                load_data->loading_for = (const ImageAndFrame){0};
                break;
            }
            if (load_data->buf_capacity - load_data->buf_used < g->payload_sz) {
                if (load_data->buf_used + g->payload_sz > MAX_DATA_SZ || data_fmt != PNG) {
                    if (hides_data_errors(g)) {
                        log_error("Too much image data");
                        ABRT(IMAGE_FILE_ERROR_CODE, "%s", IMAGE_FILE_ERROR_MSG);
                    }
                    ABRT("EFBIG", "Too much data");
                }
                load_data->buf_capacity = MAX(MIN(2 * load_data->buf_capacity, MAX_DATA_SZ), load_data->buf_used + g->payload_sz);
                load_data->buf = realloc(load_data->buf, load_data->buf_capacity);
                if (load_data->buf == NULL) {
                    load_data->buf_capacity = 0;
                    load_data->buf_used = 0;
                    ABRT("ENOMEM", "Out of memory");
                }
            }
            memcpy(load_data->buf + load_data->buf_used, payload, g->payload_sz);
            load_data->buf_used += g->payload_sz;
            if (!g->more) {
                load_data->loading_completed_successfully = true;
                load_data->loading_for = (const ImageAndFrame){0};
            }
            break;
        case 'f': // file
        case 'F': // verified file
        case 't': // temporary file
        case 'T': // verified temporary file
        case 's': // POSIX shared memory
        case 'S': // verified POSIX shared memory
        {
            if (g->payload_sz > 2048) ABRT("EINVAL", "Filename too long");
            snprintf(fname, sizeof(fname) / sizeof(fname[0]), "%.*s", (int)g->payload_sz, payload);
            // When the data needs further processing the entire (possibly
            // compressed) payload is needed, otherwise reading more than the
            // expected number of bytes is pointless.
            const size_t max_to_read = (g->compressed || data_fmt == PNG) ? MAX_DATA_SZ : load_data->data_sz;
            bool may_remove = false, ok = false;
            // The verified mediums have proof of access before the name
            uint8_t token_header[TOKEN_HEADER_SIZE];
            const size_t prefix_sz = transmission_type == 'F'       ? file_metadata_size(fname)
                                     : has_token(transmission_type) ? token_prefix_size(fname, token_header)
                                                                    : 0;
            const char *name = fname + prefix_sz + (transmission_type == 'F' && prefix_sz ? SYSTEM_ID_SIZE + 1 : 0);
            // A name cannot contain NUL bytes, which would otherwise truncate it
            if (memchr(payload, 0, g->payload_sz)) {
                FAIL_IMAGE_FILE("Refusing to read image file as its name has a NUL byte: %s", fname);
            } else if (!prefix_sz && (transmission_type == 'F' || has_token(transmission_type))) {
                FAIL_IMAGE_FILE("Refusing to read image file as the proof of access to it is missing");
            } else if (transmission_type == 'F' && !system_id_matches(fname + prefix_sz)) {
                // Checked before anything is done with the file, so that
                // programs on other computers cannot find out anything about it,
                // even if they know its metadata, for example, because it is
                // from a disk image. name is not valid in this case.
                FAIL_IMAGE_FILE("Refusing to read image file as the system id does not match, the program is probably running on another computer");
            } else {
                ok = load_image_data_from_file(self, g, transmission_type, name, fname, prefix_sz, token_header, max_to_read, &may_remove);
            }
            // Client created temporary files and shared memory objects are
            // removed even when loading fails, so that they are not left
            // behind to accumulate. See load_image_data_from_file() for when.
            if (may_remove) {
                if (is_temp_file_transmission(transmission_type) && strstr(name, "tty-graphics-protocol") != NULL) {
                    if (global_state.boss) {
                        call_boss(safe_delete_temp_file, "s", name);
                    } else delete_temp_image_file(name);
                } else if (is_shm_transmission(transmission_type)) shm_unlink(name);
            }
            load_data->loading_completed_successfully = ok;
            if (!ok) { // the error response has already been set
                free_load_data(load_data);
                return NULL;
            }
        } break;
        default: ABRT("EINVAL", "Unknown transmission type: %c", g->transmission_type);
    }
    return img;
}

// The number of bytes actually read is the size of the file the client asked
// kitty to read, which it must not learn for files it cannot read itself, so
// when transmitting via a file report the generic image file error instead.
#define ABRT_INSUFFICIENT_DATA(buf_used, data_sz)                                     \
    {                                                                                 \
        if (hides_data_errors(g)) {                                                   \
            log_error("Insufficient image data: %zu < %zu", (buf_used), (data_sz));   \
            ABRT(IMAGE_FILE_ERROR_CODE, "%s", IMAGE_FILE_ERROR_MSG);                  \
        }                                                                             \
        ABRT("ENODATA", "Insufficient image data: %zu < %zu", (buf_used), (data_sz)); \
    }

// Decoding errors for data read from a file tell the client things about the
// contents of a file it may not be able to read itself, for example, that it
// is empty, or has a valid zlib header at some offset, so replace them with the
// generic image file error.
static void
mask_decode_error_for_file_transmission(const GraphicsCommand *g) {
    if (hides_data_errors(g)) {
        log_error("Failed to decode image file data with error: %s", command_response);
        set_command_failed_response(IMAGE_FILE_ERROR_CODE, "%s", IMAGE_FILE_ERROR_MSG);
    }
}

static Image *
process_image_data(GraphicsManager *self, Image *img, const GraphicsCommand *g, const uint32_t data_fmt) {
    bool needs_processing = g->compressed || data_fmt == PNG;
    if (needs_processing) {
        uint8_t *buf;
        size_t bufsz;
#define IB                                        \
    {                                             \
        buf = self->currently_loading.buf;        \
        bufsz = self->currently_loading.buf_used; \
    }
        switch (g->compressed) {
            case 'z':
                IB;
                if (!inflate_zlib(&self->currently_loading, buf, bufsz)) {
                    self->currently_loading.loading_completed_successfully = false;
                    mask_decode_error_for_file_transmission(g);
                    return NULL;
                }
                break;
            case 's':
            case 'p':
                // the pixels of PNG images are not known until they are decoded
                if (data_fmt == PNG) ABRT("EINVAL", "zstd compression cannot be used with PNG images");
                if (g->compressed == 'p' && self->currently_loading.indexed_px_sz) ABRT("EINVAL", "The planar filter cannot be used with indexed color images");
                IB;
                if (!inflate_zstd(&self->currently_loading, buf, bufsz, g->compressed == 'p')) {
                    self->currently_loading.loading_completed_successfully = false;
                    mask_decode_error_for_file_transmission(g);
                    return NULL;
                }
                break;
            case 0: break;
            default: ABRT("EINVAL", "Unknown image compression: %c", g->compressed);
        }
        switch (data_fmt) {
            case PNG:
                IB;
                if (!inflate_png(&self->currently_loading, buf, bufsz)) {
                    self->currently_loading.loading_completed_successfully = false;
                    mask_decode_error_for_file_transmission(g);
                    return NULL;
                }
                break;
            default: break;
        }
#undef IB
        self->currently_loading.data = self->currently_loading.buf;
        if (self->currently_loading.buf_used < self->currently_loading.data_sz) {
            ABRT_INSUFFICIENT_DATA(self->currently_loading.buf_used, self->currently_loading.data_sz);
        }
    } else {
        if (self->currently_loading.buf_used < self->currently_loading.data_sz) {
            ABRT_INSUFFICIENT_DATA(self->currently_loading.buf_used, self->currently_loading.data_sz);
        } else self->currently_loading.data = self->currently_loading.buf;
        self->currently_loading.loading_completed_successfully = true;
    }
    return img;
}

static Image *
initialize_load_data(
    GraphicsManager *self, const GraphicsCommand *g, Image *img, const unsigned char transmission_type, const uint32_t data_fmt, const uint32_t frame_id) {
    free_load_data(&self->currently_loading);
    self->currently_loading = (const LoadData){0};
    self->currently_loading.start_command = *g;
    self->currently_loading.width = g->data_width;
    self->currently_loading.height = g->data_height;
    switch (data_fmt) {
        case PNG:
            if (g->data_sz > MAX_DATA_SZ) ABRT("EINVAL", "PNG data size too large");
            self->currently_loading.is_4byte_aligned = true;
            self->currently_loading.is_opaque = false;
            self->currently_loading.data_sz = g->data_sz ? g->data_sz : 1024 * 100;
            break;
        case RGB:
        case RGBA:
            self->currently_loading.data_sz = (size_t)g->data_width * g->data_height * (data_fmt / 8);
            if (!self->currently_loading.data_sz) ABRT("EINVAL", "Zero width/height not allowed");
            self->currently_loading.is_4byte_aligned = data_fmt == RGBA || (self->currently_loading.width % 4 == 0);
            self->currently_loading.is_opaque = data_fmt == RGB;
            break;
        case INDEXED:
        case INDEXED_ALPHA:
            self->currently_loading.indexed_px_sz = data_fmt / 8;
            self->currently_loading.data_sz = (size_t)g->data_width * g->data_height * self->currently_loading.indexed_px_sz;
            if (!self->currently_loading.data_sz) ABRT("EINVAL", "Zero width/height not allowed");
            self->currently_loading.is_4byte_aligned = ((size_t)self->currently_loading.width * self->currently_loading.indexed_px_sz) % 4 == 0;
            self->currently_loading.is_opaque = data_fmt == INDEXED;
            break;
        default: ABRT("EINVAL", "Unknown image format: %u", data_fmt);
    }
    self->currently_loading.loading_for.image_id = img->internal_id;
    self->currently_loading.loading_for.frame_id = frame_id;
    if (transmission_type == 'd') {
        self->currently_loading.buf_capacity = self->currently_loading.data_sz + (g->compressed ? 1024 : 10); // compression header
        // Blank data is only read, so as calloc() it takes no memory for large images
        self->currently_loading.buf = g->handle_verb == 'b' ? calloc(1, self->currently_loading.buf_capacity) : malloc(self->currently_loading.buf_capacity);
        self->currently_loading.buf_used = 0;
        if (self->currently_loading.buf == NULL) {
            self->currently_loading.buf_capacity = 0;
            self->currently_loading.buf_used = 0;
            ABRT("ENOMEM", "Out of memory");
        }
    }
    return img;
}

#define INIT_CHUNKED_LOAD                                                 \
    {                                                                     \
        self->currently_loading.start_command.more = g->more;             \
        self->currently_loading.start_command.payload_sz = g->payload_sz; \
        g = &self->currently_loading.start_command;                       \
        tt = g->transmission_type ? g->transmission_type : 'd';           \
        fmt = g->format ? g->format : RGBA;                               \
    }

static void
upload_to_gpu(GraphicsManager *self, Image *img, const bool is_opaque, const bool is_4byte_aligned, const uint8_t *data) {
    if (!self->context_made_current_for_this_command) {
        if (!self->window_id) return;
        if (!make_window_context_current(self->window_id)) return;
        self->context_made_current_for_this_command = true;
    }
    if (!img->texture) return;
    if (img->texture->refcnt > 1) {
        // the texture is shared with copies of the image, for paused
        // rendering or the scrollback pager, which keep showing what it has
        clear_texture_ref(&img->texture);
        img->texture = new_texture_ref();
        // the layers have the id of the texture, which the copies can free
        set_layers_dirty(self);
    }
    if (img->indexed_px_sz) send_indexed_image_to_gpu(&img->texture->id, data, img->width, img->height, img->indexed_px_sz, is_4byte_aligned);
    else send_image_to_gpu(&img->texture->id, data, img->width, img->height, is_opaque, is_4byte_aligned, true, REPEAT_CLAMP_TO_EDGE);
}

// Adds an image created by kitty itself to self, a graphics manager without a
// disk cache, such as that used for the copies of images for the scrollback
// pager, see grman_copy_images_for_pager(). Its frame is in the disk cache of
// owner, the graphics manager of the window that will use the image. rgba has
// width * height pixels whose alpha is not premultiplied. Returns false with
// a Python exception set on failure.
bool
grman_add_rgba_image(GraphicsManager *self, GraphicsManager *owner, uint32_t client_id, uint32_t width, uint32_t height, const uint8_t *rgba) {
    if (width > MAX_IMAGE_DIMENSION || height > MAX_IMAGE_DIMENSION) {
        PyErr_Format(PyExc_ValueError, "Image too large, width or height greater than %u", MAX_IMAGE_DIMENSION);
        return false;
    }
    const size_t sz = (size_t)4 * width * height;
    void *data = malloc(sz);
    if (!data) {
        PyErr_NoMemory();
        return false;
    }
    memcpy(data, rgba, sz);
    Image *img = img_by_client_id(self, client_id);
    if (img) remove_image(self, img);
    bool existing;
    img = find_or_create_image(self, client_id, &existing);
    img->atime = monotonic();
    img->width = width;
    img->height = height;
    img->frames_cache = Py_NewRef(owner->disk_cache);
    img->root_frame = (const Frame){.id = ++img->frame_id_counter, .is_4byte_aligned = true, .width = width, .height = height};
    // Upload before caching, the cache takes ownership of the data
    owner->context_made_current_for_this_command = false;
    upload_to_gpu(owner, img, false, true, data);
    owner->context_made_current_for_this_command = false;
    if (!add_to_cache(self, img, img->root_frame.id, &data, sz, false)) {
        free(data);
        remove_image(self, img);
        if (!PyErr_Occurred()) PyErr_SetString(PyExc_OSError, "Failed to store image data in cache");
        return false;
    }
    img->used_storage = sz;
    self->used_storage += sz;
    img->root_frame_data_loaded = true;
    return true;
}

static Image *
handle_add_command(GraphicsManager *self, const GraphicsCommand *g, const uint8_t *payload, bool *is_dirty, uint32_t iid, bool is_query, id_type keep_image) {
    bool existing, init_img = true;
    Image *img = NULL;
    unsigned char tt = g->transmission_type ? g->transmission_type : 'd';
    uint32_t fmt = g->format ? g->format : RGBA;
    // the f private command starts a transmission, as that of a file does
    if (tt == 'd' && g->handle_verb != 'f' && self->currently_loading.loading_for.image_id) init_img = false;
    if (init_img) {
        self->currently_loading.loading_for = (const ImageAndFrame){0};
        if (g->data_width > MAX_IMAGE_DIMENSION || g->data_height > MAX_IMAGE_DIMENSION)
            ABRT("EINVAL", "Image too large, width or height greater than %u", MAX_IMAGE_DIMENSION);
        remove_images(self, add_trim_predicate, keep_image);
        img = find_or_create_image(self, iid, &existing);
        // the data transmitted now, which replaces that of an existing image, see grman_copy_images_for_pager()
        static uint64_t data_id_counter = 0;
        img->data_id = ++data_id_counter;
        if (existing) {
            // data sent for the handle is for what is being replaced
            img->handle = 0;
            free_image_resources(self, img);
            img->texture = new_texture_ref();
            img->root_frame_data_loaded = false;
            img->indexed_px_sz = 0;
            img->is_drawn = false;
            img->current_frame_shown_at = 0;
            img->extra_framecnt = 0;
            img->current_frame_index = 0;
            img->animation_duration = 0;
            img->animation_state = ANIMATION_STOPPED;
            img->max_loops = 0;
            img->current_loop = 0;
            *is_dirty = true;
            set_layers_dirty(self);
        } else {
            img->client_number = g->image_number;
            if (!img->client_id && img->client_number) {
                set_client_id(self, img, get_free_client_id(self));
                iid = img->client_id;
            }
        }
        img->atime = monotonic();
        img->used_storage = 0;
        if (!initialize_load_data(self, g, img, tt, fmt, 0)) return NULL;
        self->currently_loading.start_command.id = iid;
    } else {
        INIT_CHUNKED_LOAD;
        img = img_by_internal_id(self, self->currently_loading.loading_for.image_id);
        if (img == NULL) {
            self->currently_loading.loading_for = (const ImageAndFrame){0};
            ABRT("EILSEQ", "More payload loading refers to non-existent image");
        }
    }
    img = load_image_data(self, img, g, tt, fmt, payload);
    if (!img || !self->currently_loading.loading_completed_successfully) return NULL;
    self->currently_loading.loading_for = (const ImageAndFrame){0};
    img = process_image_data(self, img, g, fmt);
    if (!img) return NULL;
    const size_t px_sz = self->currently_loading.indexed_px_sz ? self->currently_loading.indexed_px_sz : (self->currently_loading.is_opaque ? 3 : 4);
    size_t required_sz = px_sz * self->currently_loading.width * self->currently_loading.height;
    if (self->currently_loading.data_sz != required_sz)
        ABRT(
            "EINVAL",
            "Image dimensions: %ux%u do not match data size: %zu, expected size: %zu",
            self->currently_loading.width,
            self->currently_loading.height,
            self->currently_loading.data_sz,
            required_sz);
    if (self->currently_loading.loading_completed_successfully) {
        img->width = self->currently_loading.width;
        img->height = self->currently_loading.height;
        img->indexed_px_sz = self->currently_loading.indexed_px_sz;
        if (img->root_frame.id) remove_from_cache(self, img, img->root_frame.id);
        img->root_frame = (const Frame){
            .id = ++img->frame_id_counter,
            .is_opaque = self->currently_loading.is_opaque,
            .is_4byte_aligned = self->currently_loading.is_4byte_aligned,
            .width = img->width,
            .height = img->height,
            .transient = (g->usage_hints & GRAPHICS_USAGE_HINT_TRANSIENT) != 0,
        };
        if (!is_query) {
            // Upload before caching, the cache takes ownership of the data
            upload_to_gpu(self, img, img->root_frame.is_opaque, img->root_frame.is_4byte_aligned, self->currently_loading.data);
            // A blank frame is not written to disk, as it is replaced soon by
            // its data, which is cached as usual
            if (!add_load_data_to_cache(self, img, img->root_frame.id, img->root_frame.transient || g->handle_verb == 'b')) {
                if (PyErr_Occurred()) PyErr_Print();
                ABRT("ENOSPC", "Failed to store image data in cache");
            }
            self->used_storage += required_sz;
            img->used_storage = required_sz;
        }
        img->unverified_medium = is_query ? 0 : unverified_medium(g);
        img->root_frame_data_loaded = true;
    }
    return img;
#undef MAX_DATA_SZ
}

static const char *
supported_keys_for_query(const GraphicsCommand *g) {
    // A query with e=<action> is a feature query. Echo back every key from it
    // that has a non-default value which is supported when used with that
    // action, so that clients can detect support for protocol features. A
    // leading e=<action> tells the client that the action itself is supported.
    static char buf[512];
    size_t pos = 0;
    buf[0] = 0;
    const unsigned char action = g->report_supported;
    if (!action || !strchr("tTqpdfacr", action)) return buf;
#define print(fmt, ...) \
    if (sizeof(buf) - 1 > pos) pos += snprintf(buf + pos, sizeof(buf) - pos, fmt, __VA_ARGS__)
#define ECHO_FLAG(key, attr) \
    if (g->attr) print(",%c=%c", key, g->attr)
#define ECHO_UINT(key, attr) \
    if (g->attr) print(",%c=%u", key, g->attr)
#define ECHO_INT(key, attr) \
    if (g->attr) print(",%c=%d", key, g->attr)
#define ECHO_ONE(key, attr) \
    if (g->attr == 1) print(",%c=%u", key, 1u)
    print(",e=%c", action);
    switch (action) {
        case 't':
        case 'T':
        case 'q':
        case 'f': {
            if (!OPT(harden_graphics_protocol).block || !unverified_medium(g)) ECHO_FLAG('t', transmission_type);
            ECHO_FLAG('o', compressed);
            const uint32_t fmt = g->format;
            if (fmt == RGB || fmt == RGBA || fmt == PNG || (action != 'f' && (fmt == INDEXED || fmt == INDEXED_ALPHA))) print(",f=%u", fmt);
            if (g->data_width <= MAX_IMAGE_DIMENSION) ECHO_UINT('s', data_width);
            if (g->data_height <= MAX_IMAGE_DIMENSION) ECHO_UINT('v', data_height);
            ECHO_UINT('S', data_sz);
            ECHO_UINT('O', data_offset);
            if (g->usage_hints && !(g->usage_hints & ~GRAPHICS_USAGE_HINT_TRANSIENT)) print(",N=%u", g->usage_hints);
            if (action == 'f') {
                ECHO_UINT('x', x_offset);
                ECHO_UINT('y', y_offset);
                ECHO_UINT('c', other_frame_number);
                ECHO_UINT('r', frame_number);
                ECHO_INT('z', gap);
                ECHO_ONE('X', blend_mode);
                ECHO_UINT('Y', bgcolor);
            }
            if (action != 'T') break;
        } /* fallthrough */
        case 'p':
            ECHO_UINT('p', placement_id);
            ECHO_UINT('x', x_offset);
            ECHO_UINT('y', y_offset);
            ECHO_UINT('w', width);
            ECHO_UINT('h', height);
            ECHO_UINT('X', cell_x_offset);
            ECHO_UINT('Y', cell_y_offset);
            ECHO_UINT('c', num_cells);
            ECHO_UINT('r', num_lines);
            ECHO_ONE('C', cursor_movement);
            ECHO_ONE('U', unicode_placement);
            if (g->sampling_mode <= SAMPLING_NEAREST) ECHO_UINT('k', sampling_mode);
            ECHO_INT('z', z_index);
            ECHO_UINT('P', parent_id);
            ECHO_UINT('Q', parent_placement_id);
            ECHO_INT('H', offset_from_parent_x);
            ECHO_INT('V', offset_from_parent_y);
            break;
        case 'd':
            ECHO_FLAG('d', delete_action);
            ECHO_UINT('p', placement_id);
            ECHO_UINT('x', x_offset);
            ECHO_UINT('y', y_offset);
            ECHO_INT('z', z_index);
            break;
        case 'a':
            if (g->animation_state <= 3) ECHO_UINT('s', animation_state);
            ECHO_UINT('v', loop_count);
            ECHO_UINT('r', frame_number);
            ECHO_UINT('c', other_frame_number);
            ECHO_INT('z', gap);
            break;
        case 'c':
            ECHO_UINT('r', frame_number);
            ECHO_UINT('c', other_frame_number);
            ECHO_UINT('x', x_offset);
            ECHO_UINT('y', y_offset);
            ECHO_UINT('w', width);
            ECHO_UINT('h', height);
            ECHO_UINT('X', cell_x_offset);
            ECHO_UINT('Y', cell_y_offset);
            ECHO_ONE('C', compose_mode);
            break;
        case 'r': ECHO_UINT('r', frame_number); break;
    }
#undef ECHO_ONE
#undef ECHO_INT
#undef ECHO_UINT
#undef ECHO_FLAG
#undef print
    return buf;
}

static const char *
finish_command_response_with_keys(const GraphicsCommand *g, bool data_loaded, const char *extra_keys) {
    static char rbuf[sizeof(command_response) / sizeof(command_response[0]) + 1024];
    bool is_ok_response = !command_response[0];
    if (g->quiet) {
        if (is_ok_response || g->quiet > 1) return NULL;
    }
    if (g->id || g->image_number) {
        if (is_ok_response) {
            if (!data_loaded) return NULL;
            snprintf(command_response, 10, "OK");
        }
        size_t pos = 0;
        rbuf[pos++] = 'G';
#define print(fmt, ...) \
    if (arraysz(rbuf) - 1 > pos) pos += snprintf(rbuf + pos, arraysz(rbuf) - 1 - pos, fmt, __VA_ARGS__)
        if (g->id) print("i=%u", g->id);
        if (g->image_number) print(",I=%u", g->image_number);
        if (g->placement_id) print(",p=%u", g->placement_id);
        if (g->num_lines && (g->action == 'f' || g->action == 'a')) print(",r=%u", g->num_lines);
        if (is_ok_response && extra_keys) print("%s", extra_keys);
        print(";%s", command_response);
        return rbuf;
#undef print
    }
    return NULL;
}

static const char *
finish_command_response(const GraphicsCommand *g, bool data_loaded) {
    return finish_command_response_with_keys(g, data_loaded, NULL);
}

// }}}

// Displaying images {{{

static void
update_src_rect(ImageRef *ref, Image *img) {
    // The src rect in texture co-ords [0, 1] with origin at top-left corner of image
    ref->src_rect.left = (float)ref->src_x / (float)img->width;
    ref->src_rect.right = (float)(ref->src_x + ref->src_width) / (float)img->width;
    ref->src_rect.top = (float)ref->src_y / (float)img->height;
    ref->src_rect.bottom = (float)(ref->src_y + ref->src_height) / (float)img->height;
}

// The images of Unicode placeholders can extend past the right and bottom edges
// of the image, do not draw those parts, as sampling there repeats the edge pixels
static void
clip_to_image(ImageRenderData *rd) {
    if (rd->src_rect.right > 1.f) {
        rd->dest_rect.right =
            rd->dest_rect.left + (rd->dest_rect.right - rd->dest_rect.left) * (1.f - rd->src_rect.left) / (rd->src_rect.right - rd->src_rect.left);
        rd->src_rect.right = 1.f;
    }
    if (rd->src_rect.bottom > 1.f) {
        rd->dest_rect.bottom =
            rd->dest_rect.top + (rd->dest_rect.bottom - rd->dest_rect.top) * (1.f - rd->src_rect.top) / (rd->src_rect.bottom - rd->src_rect.top);
        rd->src_rect.bottom = 1.f;
    }
}

static void
update_sample_rect(ImageRef *ref, const Image *img) {
    ref->sample_rect.left = (ref->src_x + 0.5f) / (float)img->width;
    ref->sample_rect.right = (ref->src_x + ref->src_width - 0.5f) / (float)img->width;
    ref->sample_rect.top = (ref->src_y + 0.5f) / (float)img->height;
    ref->sample_rect.bottom = (ref->src_y + ref->src_height - 0.5f) / (float)img->height;
}

static void
update_dest_rect(ImageRef *ref, uint32_t num_cols, uint32_t num_rows, CellPixelSize cell) {
    uint32_t t;
    const bool auto_cols = num_cols == 0, auto_rows = num_rows == 0;
    if (auto_cols) {
        if (auto_rows) {
            t = (uint32_t)(ref->src_width * ref->scale + ref->cell_x_offset);
            num_cols = t / cell.width;
            if (t > num_cols * cell.width) num_cols += 1;
        } else {
            double height_px = cell.height * num_rows + ref->cell_y_offset;
            double width_px = height_px * ref->src_width / (double)ref->src_height;
            num_cols = (uint32_t)ceil(width_px / cell.width);
        }
    }
    if (auto_rows) {
        if (auto_cols) {
            t = (uint32_t)(ref->src_height * ref->scale + ref->cell_y_offset);
            num_rows = t / cell.height;
            if (t > num_rows * cell.height) num_rows += 1;
        } else {
            double width_px = cell.width * num_cols + ref->cell_x_offset;
            double height_px = width_px * ref->src_height / (double)ref->src_width;
            num_rows = (uint32_t)ceil(height_px / cell.height);
        }
    }
    ref->effective_num_rows = num_rows;
    ref->effective_num_cols = num_cols;
}

// The size in cells of a virtual placement. If its number of columns or rows is not set, they are computed in such a way
// that the image is as close as possible to its natural size, with the size of a cell when it was placed, as the
// program then wrote the placeholder cells for that size.
static void
virtual_placement_size(const Image *img, const ImageRef *ref, uint32_t *num_cols, uint32_t *num_rows) {
    const CellPixelSize cell = ref->placed.cell;
    *num_cols = ref->num_cols ? ref->num_cols : (img->width + cell.width - 1) / cell.width;
    *num_rows = ref->num_rows ? ref->num_rows : (img->height + cell.height - 1) / cell.height;
}

static ImageRef *
create_ref(Image *img, ImageRef *clone_from) {
    ImageRef *ans = calloc(1, sizeof(ImageRef));
    if (!ans) fatal("Out of memory creating ImageRef");
    if (clone_from) *ans = *clone_from;
    ans->internal_id = next_id(&img->ref_id_counter);
    if (vt_is_end(vt_insert(&img->refs_by_internal_id, ans->internal_id, ans))) fatal("Out of memory");
    return ans;
}

static inline bool
is_cell_image(const ImageRef *self) {
    return self->virtual_ref_id != 0;
}

// Create a real image ref for a virtual image ref (placement) positioned in the
// given cells. This is used for images positioned using Unicode placeholders.
//
// The image is resized to fit a box of cells with dimensions
// `image_ref->columns` by `image_ref->rows`. The parameters `img_col`,
// `img_row, `columns`, `rows` describe a part of this box that we want to
// display.
//
// Parameters:
// - `self` - the graphics manager
// - `screen_row` - the starting row of the screen
// - `screen_col` - the starting column of the screen
// - `image_id` - the id of the image
// - `placement_id` - the id of the placement (0 to find it automatically), it
//                    must be a virtual placement
// - `img_col` - the column of the image box we want to start with (base 0)
// - `img_row` - the row of the image box we want to start with (base 0)
// - `columns` - the number of columns we want to display
// - `rows` - the number of rows we want to display
// - `cell` - the size of a screen cell
void
grman_put_cell_image(
    GraphicsManager *self,
    uint32_t screen_row,
    uint32_t screen_col,
    uint32_t image_id,
    uint32_t placement_id,
    uint32_t img_col,
    uint32_t img_row,
    uint32_t columns,
    uint32_t rows,
    uint32_t smooth_scroll_region,
    CellPixelSize cell) {
    Image *img = img_by_client_id(self, image_id);
    if (img == NULL) return;

    ImageRef *virt_img_ref = NULL;
    if (placement_id) {
        // Find the placement by the id. It must be a virtual placement.
        iter_refs(img) {
            ImageRef *r = i.data->val;
            if (r->is_virtual_ref && r->client_id == placement_id) {
                virt_img_ref = r;
                break;
            }
        }
    } else {
        // Find the first virtual image placement.
        iter_refs(img) {
            ImageRef *r = i.data->val;
            if (r->is_virtual_ref) {
                virt_img_ref = r;
                break;
            }
        }
    }

    if (!virt_img_ref) return;

    // Create the ref structure on stack first. We will not create a real
    // reference if the image is completely out of bounds.
    ImageRef ref = {0};
    ref.virtual_ref_id = virt_img_ref->internal_id;
    ref.smooth_scroll_region = smooth_scroll_region;

    uint32_t img_rows, img_columns;
    virtual_placement_size(img, virt_img_ref, &img_columns, &img_rows);

    ref.start_row = screen_row;
    ref.start_column = screen_col;
    ref.num_cols = columns;
    ref.num_rows = rows;

    // The image is fit to the destination box of size
    //    (cell.width * img_columns) by (cell.height * img_rows)
    // The conversion from source (image) coordinates to destination (box)
    // coordinates is done by the following formula:
    //    x_dst = x_src * x_scale + x_offset
    //    y_dst = y_src * y_scale + y_offset
    float x_offset, y_offset, x_scale, y_scale;

    // Fit the image to the box while preserving aspect ratio
    if (img->width * img_rows * cell.height > img->height * img_columns * cell.width) {
        // Fit to width and center vertically.
        x_offset = 0;
        x_scale = (float)(img_columns * cell.width) / MAX(1u, img->width);
        y_scale = x_scale;
        y_offset = (img_rows * cell.height - img->height * y_scale) / 2;
    } else {
        // Fit to height and center horizontally.
        y_offset = 0;
        y_scale = (float)(img_rows * cell.height) / MAX(1u, img->height);
        x_scale = y_scale;
        x_offset = (img_columns * cell.width - img->width * x_scale) / 2;
    }

    // Now we can compute source (image) coordinates from destination (box)
    // coordinates by formula:
    //     x_src = (x_dst - x_offset) / x_scale
    //     y_src = (y_dst - y_offset) / y_scale

    // Destination (box) coordinates of the rectangle we want to display.
    uint32_t x_dst = img_col * cell.width;
    uint32_t y_dst = img_row * cell.height;
    uint32_t w_dst = columns * cell.width;
    uint32_t h_dst = rows * cell.height;

    // Compute the source coordinates of the rectangle.
    ref.src_x = (x_dst - x_offset) / x_scale;
    ref.src_y = (y_dst - y_offset) / y_scale;
    ref.src_width = w_dst / x_scale;
    ref.src_height = h_dst / y_scale;

    // If the top left corner is out of bounds of the source image, we can
    // adjust cell offsets and the starting row/column. And if the rectangle is
    // completely out of bounds, we can avoid creating a real reference. This
    // is just an optimization, the image will be displayed correctly even if we
    // do not do this.
    if (ref.src_x < 0) {
        ref.src_width += ref.src_x;
        ref.cell_x_offset = (uint32_t)(-ref.src_x * x_scale);
        ref.src_x = 0;
        uint32_t col_offset = ref.cell_x_offset / cell.width;
        ref.cell_x_offset %= cell.width;
        ref.start_column += col_offset;
        if (ref.num_cols <= col_offset) return;
        ref.num_cols -= col_offset;
    }
    if (ref.src_y < 0) {
        ref.src_height += ref.src_y;
        ref.cell_y_offset = (uint32_t)(-ref.src_y * y_scale);
        ref.src_y = 0;
        uint32_t row_offset = ref.cell_y_offset / cell.height;
        ref.cell_y_offset %= cell.height;
        ref.start_row += row_offset;
        if (ref.num_rows <= row_offset) return;
        ref.num_rows -= row_offset;
    }

    // For the bottom right corner we can remove only completely empty rows and
    // columns.
    if (ref.src_x + ref.src_width > img->width) {
        float redundant_w = ref.src_x + ref.src_width - img->width;
        uint32_t redundant_cols = (uint32_t)(redundant_w * x_scale) / cell.width;
        if (ref.num_cols <= redundant_cols) return;
        ref.src_width -= redundant_cols * cell.width / x_scale;
        ref.num_cols -= redundant_cols;
    }
    if (ref.src_y + ref.src_height > img->height) {
        float redundant_h = ref.src_y + ref.src_height - img->height;
        uint32_t redundant_rows = (uint32_t)(redundant_h * y_scale) / cell.height;
        if (ref.num_rows <= redundant_rows) return;
        ref.src_height -= redundant_rows * cell.height / y_scale;
        ref.num_rows -= redundant_rows;
    }

    // The cursor will be drawn on top of the image.
    ref.z_index = -1;

    // Create a real ref.
    ImageRef *real_ref = create_ref(img, &ref);

    img->atime = monotonic();
    set_layers_dirty(self);

    update_src_rect(real_ref, img);
    // The cells of an image are sampled as its virtual placement is. Each shows
    // a part of the whole image, so the whole image is what they can sample,
    // clamping to their parts would leave seams between them.
    real_ref->sampling_mode = virt_img_ref->sampling_mode;
    real_ref->sample_rect =
        (ImageRect){.left = 0.5f / img->width, .top = 0.5f / img->height, .right = 1.f - 0.5f / img->width, .bottom = 1.f - 0.5f / img->height};
    update_dest_rect(real_ref, ref.num_cols, ref.num_rows, cell);
}

static void remove_ref(Image *img, ImageRef *ref);
static ref_map_itr remove_ref_itr(Image *img, ref_map_itr x);

static bool
has_good_ancestry(GraphicsManager *self, ImageRef *ref) {
    ImageRef *r = ref;
    unsigned depth = 0;
    while (r->parent.img) {
        if (r == ref && depth) {
            set_command_failed_response("ECYCLE", "This parent reference creates a cycle");
            return false;
        }
        if (depth++ >= PARENT_DEPTH_LIMIT) {
            set_command_failed_response("ETOODEEP", "Too many levels of parent references");
            return false;
        }
        Image *parent = img_by_internal_id(self, r->parent.img);
        if (!parent) {
            set_command_failed_response("ENOENT", "One of the ancestors of this ref with image id: %llu not found", r->parent.img);
            return false;
        }
        ImageRef *parent_ref = ref_by_internal_id(parent, r->parent.ref);
        if (!parent_ref) {
            set_command_failed_response(
                "ENOENT", "One of the ancestors of this ref with image id: %llu and ref id: %llu not found", r->parent.img, r->parent.ref);
            return false;
        }
        r = parent_ref;
    }
    return true;
}

static uint32_t
handle_put_command(GraphicsManager *self, const GraphicsCommand *g, Cursor *c, bool *is_dirty, Image *img, CellPixelSize cell) {
    if (g->unicode_placement && g->parent_id) {
        set_command_failed_response("EINVAL", "Put command creating a virtual placement cannot refer to a parent");
        return g->id;
    }
    if (img == NULL) {
        if (g->id) img = img_by_client_id(self, g->id);
        else if (g->image_number) img = img_by_client_number(self, g->image_number);
        if (img == NULL) {
            set_command_failed_response("ENOENT", "Put command refers to non-existent image with id: %u and number: %u", g->id, g->image_number);
            return g->id;
        }
    }
    if (!img->root_frame_data_loaded) {
        set_command_failed_response("ENOENT", "Put command refers to image with id: %u that could not load its data", g->id);
        return img->client_id;
    }
    id_type parent_id = 0, parent_placement_id = 0;
    if (g->parent_id) {
        Image *parent = img_by_client_id(self, g->parent_id);
        if (!parent) {
            set_command_failed_response("ENOPARENT", "Put command refers to a parent image with id: %u that does not exist", g->parent_id);
            return g->id;
        }
        ImageRef *parent_ref = NULL;
        if (g->parent_placement_id) {
            parent_ref = ref_by_client_id(parent, g->parent_placement_id);
            if (!parent_ref) {
                set_command_failed_response(
                    "ENOPARENT",
                    "Put command refers to a parent image placement with id: %u and placement id: %u that does not exist",
                    g->parent_id,
                    g->parent_placement_id);
                return g->id;
            }
        } else {
            // The oldest placement, but not one made from Unicode placeholders, as those are transient
            iter_refs(parent) {
                ImageRef *r = i.data->val;
                if (!is_cell_image(r) && (!parent_ref || r->internal_id < parent_ref->internal_id)) parent_ref = r;
            }
            if (!parent_ref) {
                set_command_failed_response("ENOPARENT", "Put command refers to a parent image with id: %u that has no placements", g->parent_id);
                return g->id;
            }
        }
        parent_id = parent->internal_id;
        parent_placement_id = parent_ref->internal_id;
    }
    ImageRef *ref = NULL;
    if (g->placement_id && img->client_id) {
        iter_refs(img) {
            ImageRef *r = i.data->val;
            if (r->client_id == g->placement_id) {
                ref = r;
                if (parent_id && parent_id == img->internal_id && parent_placement_id && parent_placement_id == r->internal_id) {
                    set_command_failed_response("EINVAL", "Put command refers to itself as its own parent");
                    return g->id;
                }
                if (parent_id && parent_placement_id) {
                    id_type rp = ref->parent.img, rpp = ref->parent.ref;
                    ref->parent.img = parent_id;
                    ref->parent.ref = parent_placement_id;
                    bool ok = has_good_ancestry(self, ref);
                    ref->parent.img = rp;
                    ref->parent.ref = rpp;
                    if (!ok) return g->id;
                }
                break;
            }
        }
    }
    if (ref == NULL) ref = create_ref(img, NULL);

    if (img->unverified_medium) {
        self->unverified.displayed = img->unverified_medium;
        img->unverified_medium = 0;
    }
    *is_dirty = true;
    set_layers_dirty(self);
    img->atime = monotonic();
    ref->src_x = g->x_offset;
    ref->src_y = g->y_offset;
    ref->src_width = g->width ? g->width : img->width;
    ref->src_height = g->height ? g->height : img->height;
    ref->src_width = MIN(ref->src_width, img->width - ((float)img->width > ref->src_x ? ref->src_x : (float)img->width));
    ref->src_height = MIN(ref->src_height, img->height - ((float)img->height > ref->src_y ? ref->src_y : (float)img->height));
    ref->z_index = g->z_index;
    ref->start_row = c->y;
    ref->start_column = c->x;
    ref->cell_x_offset = MIN(g->cell_x_offset, cell.width - 1);
    ref->cell_y_offset = MIN(g->cell_y_offset, cell.height - 1);
    ref->num_cols = g->num_cells;
    ref->num_rows = g->num_lines;
    ref->moved_left_by = 0;
    ref->placed.cell = cell;
    ref->placed.x_offset = ref->cell_x_offset;
    ref->placed.y_offset = ref->cell_y_offset;
    ref->scale = 1.f;
    if (img->client_id) ref->client_id = g->placement_id;
    update_src_rect(ref, img);
    ref->sampling_mode = g->sampling_mode <= SAMPLING_NEAREST ? g->sampling_mode : SAMPLING_LINEAR;
    update_sample_rect(ref, img);
    update_dest_rect(ref, g->num_cells, g->num_lines, cell);
    ref->parent.img = parent_id;
    ref->parent.ref = parent_placement_id;
    ref->parent.offset.x = g->offset_from_parent_x;
    ref->parent.offset.y = g->offset_from_parent_y;
    ref->is_virtual_ref = false;
    if (g->unicode_placement) {
        ref->is_virtual_ref = true;
        ref->start_row = ref->start_column = 0;
    }
    if (ref->parent.img) {
        if (!has_good_ancestry(self, ref)) {
            remove_ref(img, ref);
            return g->id;
        }
    } else {
        // Move the cursor, the screen will take care of ensuring it is in bounds
        if (g->cursor_movement != 1 && !g->unicode_placement) {
            c->x += ref->effective_num_cols;
            if (ref->effective_num_rows) c->y += ref->effective_num_rows - 1;
        }
    }
    return img->client_id;
}

void
gpu_data_for_image(ImageRenderData *ans, float left, float top, float right, float bottom) {
    // For dest rect: x-axis is from -1 to 1, y axis is from -1 (top) to 1 (bottom)
    static const ImageRef source_rect = {.src_rect = {.left = 0, .top = 0, .bottom = 1, .right = 1}};
    ans->src_rect = source_rect.src_rect;
    ans->dest_rect = (ImageRect){.left = left, .right = right, .top = top, .bottom = bottom};
    ans->group_count = 1;
}

static bool
resolve_cell_ref(const Image *img, id_type virt_ref_id, int32_t *start_row, int32_t *start_column) {
    *start_row = 0;
    *start_column = 0;
    bool found = false;
    iter_refs((Image *)img) {
        ImageRef *ref = i.data->val;
        if (ref->virtual_ref_id == virt_ref_id) {
            if (!found || ref->start_row < *start_row) *start_row = ref->start_row;
            if (!found || ref->start_column < *start_column) *start_column = ref->start_column;
            found = true;
        }
    }
    return found;
}

// The placement at the root of the chain of parents of an image, which
// decides whether it moves with a smooth scroll region
typedef struct RootPlacement {
    int32_t start_row, start_column, num_rows, num_cols;
    uint32_t smooth_scroll_region;
} RootPlacement;

static bool
resolve_parent_offset(
    const GraphicsManager *self, const ImageRef *ref, int32_t *start_row, int32_t *start_column, bool *has_virtual_ancestor, RootPlacement *root) {
    *start_row = 0;
    *start_column = 0;
    *has_virtual_ancestor = false;
    int32_t x = 0, y = 0;
    unsigned depth = 0;
    ImageRef cell_ref = {0};
    while (ref->parent.img) {
        if (depth++ >= PARENT_DEPTH_LIMIT) return false; // either a cycle or too many ancestors
        Image *img = img_by_internal_id(self, ref->parent.img);
        if (!img) return false;
        ImageRef *parent = ref_by_internal_id(img, ref->parent.ref);
        if (!parent) return false;
        if (parent->is_virtual_ref) {
            *has_virtual_ancestor = true;
            if (!resolve_cell_ref(img, parent->internal_id, &cell_ref.start_row, &cell_ref.start_column)) return false;
            parent = &cell_ref;
        }
        x += ref->parent.offset.x;
        y += ref->parent.offset.y;
        ref = parent;
    }
    *start_row = ref->start_row + y;
    *start_column = ref->start_column + x;
    // Images move with the smooth scroll region of their root ancestor. A
    // root displayed using Unicode placeholders is the placeholder cell.
    *root = (RootPlacement){
        .start_row = ref->start_row,
        .start_column = ref->start_column,
        .num_rows = MAX(1, (int32_t)ref->effective_num_rows),
        .num_cols = MAX(1, (int32_t)ref->effective_num_cols),
        .smooth_scroll_region = ref->smooth_scroll_region};
    return true;
}

static int
cmp_pager_placements(const void *a_, const void *b_) {
    const PagerPlacement *a = a_, *b = b_;
    if (a->row != b->row) return a->row < b->row ? -1 : 1;
    if (a->column != b->column) return a->column < b->column ? -1 : 1;
    // then in the order they are drawn in, see grman_update_layers()
    if (a->z_index != b->z_index) return a->z_index < b->z_index ? -1 : 1;
    if (a->image_id != b->image_id) return a->image_id < b->image_id ? -1 : 1;
    return a->ref_id < b->ref_id ? -1 : (a->ref_id > b->ref_id ? 1 : 0);
}

// The k key of the put command that creates a placement with the SamplingMode
static const char *const sampling_keys[] = {"", ",k=1", ",k=2"};

// The c and r keys of the put command that creates a placement of the same size as ref with the current cell size.
// They are zero for images drawn at their size in pixels. When the cell size changed after such an image was placed, its
// size need not be a whole number of cells, so the larger dimension is rounded.
static void
size_in_cells_to_place_at(const Image *img, const ImageRef *ref, CellPixelSize cell, uint32_t *num_cols, uint32_t *num_rows) {
    *num_cols = ref->num_cols;
    *num_rows = ref->num_rows;
    if (ref->placed.cell.width == cell.width && ref->placed.cell.height == cell.height) return;
    if (ref->is_virtual_ref) virtual_placement_size(img, ref, num_cols, num_rows);
    else if (!ref->num_cols && !ref->num_rows && ref->scale != 1.f) {
        const float w = (ref->src_width * ref->scale + ref->cell_x_offset) / cell.width, h = (ref->src_height * ref->scale + ref->cell_y_offset) / cell.height;
        if (w >= h) *num_cols = MAX(1u, (uint32_t)roundf(w));
        else *num_rows = MAX(1u, (uint32_t)roundf(h));
    }
}

// The placements of the images of self as the escape codes with which the
// scrollback pager places them in the images copied by
// grman_copy_images_for_pager(), sorted by row and column, then in draw order. With
// virtual_placements, the virtual placements, which images shown with Unicode
// placeholders use, otherwise those that start in rows [first_row, limit_row)
// and in the columns of the screen, as those after them are not shown, and the
// placement of an image that starts after a full row could not be told apart
// from that of one that starts on the next row.
// The placements of images with parents are written where they are, without
// the parent, and the source rectangle is written in full, so that the pager
// knows the size of an image without its data. Cell images, which come from
// Unicode placeholders, are not written, the placeholders are. The caller
// frees *ans.
size_t
grman_pager_placements(
    GraphicsManager *self, bool virtual_placements, int32_t first_row, int32_t limit_row, index_type columns, CellPixelSize cell, PagerPlacement **ans) {
    size_t count = 0, capacity = 0;
    *ans = NULL;
    assign_pager_ids(self);
    iter_images(self) {
        Image *img = i.data->val;
        const uint32_t client_id = pager_client_id(img);
        if (!img->root_frame_data_loaded || !client_id) continue;
        iter_refs(img) {
            const ImageRef *ref = i.data->val;
            if (is_cell_image(ref) || ref->is_virtual_ref != virtual_placements) continue;
            int32_t row = 0, column = 0;
            if (!virtual_placements) {
                row = ref->start_row;
                column = ref->start_column;
                if (ref->parent.img) {
                    bool has_virtual_ancestor;
                    RootPlacement root;
                    if (!resolve_parent_offset(self, ref, &row, &column, &has_virtual_ancestor, &root)) continue;
                }
                if (row < first_row || row >= limit_row || column >= (int32_t)columns) continue;
                if (column < 0) column = 0;
            }
            if (count >= capacity) {
                capacity = MAX(16u, 2 * capacity);
                *ans = realloc(*ans, capacity * sizeof(**ans));
                if (!*ans) fatal("Out of memory");
            }
            PagerPlacement *p = *ans + count++;
            p->row = row;
            p->column = column;
            p->z_index = ref->z_index;
            p->image_id = img->internal_id;
            p->ref_id = ref->internal_id;
            uint32_t num_cols, num_rows;
            size_in_cells_to_place_at(img, ref, cell, &num_cols, &num_rows);
            snprintf(
                p->cmd,
                sizeof(p->cmd),
                "\x1b_Ga=p,q=2,C=1,%si=%u,p=%u,x=%u,y=%u,w=%u,h=%u,c=%u,r=%u,X=%u,Y=%u,z=%d%s\x1b\\",
                virtual_placements ? "U=1," : "",
                client_id,
                ref->client_id,
                (unsigned)ref->src_x,
                (unsigned)ref->src_y,
                (unsigned)ref->src_width,
                (unsigned)ref->src_height,
                num_cols,
                num_rows,
                ref->cell_x_offset,
                ref->cell_y_offset,
                ref->z_index,
                sampling_keys[ref->sampling_mode]);
        }
    }
    if (count > 1) qsort(*ans, count, sizeof(**ans), cmp_pager_placements);
    return count;
}

static bool
image_in_smooth_scroll_region(
    int32_t start_row, int32_t start_column, int32_t num_rows, int32_t num_cols, bool horizontal, int32_t left, int32_t top, int32_t right, int32_t bottom) {
    // Whether an image that is not yet moving with a region moves with it: it
    // must be within the rectangle across the direction of scrolling and
    // intersect it along it. See docs/smooth-scrolling-protocol.rst
    if (horizontal) return start_row >= top && start_row + num_rows <= bottom && start_column < right && start_column + num_cols > left;
    return start_column >= left && start_column + num_cols <= right && start_row < bottom && start_row + num_rows > top;
}

static uint8_t
layer_region_for_image(const ImageLayerRegion *regions, unsigned num_regions, const RootPlacement *p) {
    // One plus the index of the region the image is drawn with, zero if none
    if (p->smooth_scroll_region) {
        for (unsigned k = 0; k < num_regions; k++)
            if (regions[k].id == p->smooth_scroll_region) return (uint8_t)(k + 1);
        return 0;
    }
    for (unsigned k = 0; k < num_regions; k++) {
        const ImageLayerRegion *r = regions + k;
        if (image_in_smooth_scroll_region(p->start_row, p->start_column, p->num_rows, p->num_cols, r->horizontal, r->left, r->top, r->right, r->bottom))
            return (uint8_t)(k + 1);
    }
    return 0;
}


bool
grman_update_layers(
    GraphicsManager *self,
    unsigned int scrolled_by,
    float scroll_offset_lines,
    float screen_left,
    float screen_top,
    float dx,
    float dy,
    unsigned int num_cols,
    unsigned int num_rows,
    CellPixelSize cell,
    const ImageLayerRegion *regions,
    unsigned num_regions) {
    num_regions = MIN(num_regions, MAX_IMAGE_LAYER_REGIONS);
    if (self->last_scrolled_by != scrolled_by || self->last_scroll_offset_lines != scroll_offset_lines) set_layers_dirty(self);
    if (UNLIKELY(num_regions || self->last_num_layer_regions)) {
        bool changed = num_regions != self->last_num_layer_regions;
        for (unsigned k = 0; k < num_regions && !changed; k++) {
            const ImageLayerRegion *a = regions + k, *b = self->last_layer_regions + k;
            changed = a->id != b->id || a->offset != b->offset || a->horizontal != b->horizontal || a->left != b->left || a->top != b->top ||
                      a->right != b->right || a->bottom != b->bottom;
        }
        if (changed) {
            set_layers_dirty(self);
            if (num_regions) memcpy(self->last_layer_regions, regions, num_regions * sizeof(regions[0]));
            self->last_num_layer_regions = num_regions;
        }
    }
    self->last_scrolled_by = scrolled_by;
    self->last_scroll_offset_lines = scroll_offset_lines;
    if (!self->layers_dirty) return false;
    self->layers_dirty = false;
    size_t i;
    self->num_of_below_refs = 0;
    self->num_of_negative_refs = 0;
    self->num_of_positive_refs = 0;
    self->num_of_indexed_refs = 0;
    self->num_of_smooth_scroll_refs = 0;
    ImageRect r;
    float screen_width = dx * num_cols, screen_height = dy * num_rows;
    // NDC y increases downwards, see gpu/api.h
    float screen_bottom = screen_top + screen_height;
    float screen_width_px = num_cols * cell.width;
    float screen_height_px = num_rows * cell.height;
    float y0 = screen_top + dy * ((float)scrolled_by + scroll_offset_lines);

    // Iterate over all visible refs and create render data
    self->render_data.count = 0;

    for (image_map_itr imgitr = vt_first(&self->images_by_internal_id); !vt_is_end(imgitr);) {
        Image *img = imgitr.data->val;
        bool was_drawn = img->is_drawn, ref_removed = false;
        img->is_drawn = false;

        for (ref_map_itr refitr = vt_first(&img->refs_by_internal_id); !vt_is_end(refitr);) {
            ImageRef *ref = refitr.data->val;
            if (ref->is_virtual_ref) {
                refitr = vt_next(refitr);
                continue;
            }
            int32_t start_row = ref->start_row, start_column = ref->start_column;
            RootPlacement root = {
                .start_row = start_row,
                .start_column = start_column,
                .num_rows = MAX(1, (int32_t)ref->effective_num_rows),
                .num_cols = MAX(1, (int32_t)ref->effective_num_cols),
                .smooth_scroll_region = ref->smooth_scroll_region};
            if (ref->parent.img) {
                bool has_virtual_ancestor;
                if (!resolve_parent_offset(self, ref, &start_row, &start_column, &has_virtual_ancestor, &root)) {
                    if (!has_virtual_ancestor) {
                        refitr = remove_ref_itr(img, refitr);
                        ref_removed = true;
                    } else refitr = vt_next(refitr);
                    continue;
                }
            }
            r.top = y0 + start_row * dy + dy * (float)ref->cell_y_offset / (float)cell.height;
            r.left = screen_left + start_column * dx + dx * (float)ref->cell_x_offset / (float)cell.width;

            int32_t nr = ref->num_rows, nc = ref->num_cols;
            if (nr) {
                r.bottom = y0 + (start_row + nr) * dy;
                if (nc) r.right = screen_left + (start_column + nc) * dx;
                else {
                    double height_px = (((double)r.bottom - r.top) / screen_height) * screen_height_px;
                    double width_px = height_px * ref->src_width / (double)ref->src_height;
                    r.right = r.left + (float)((width_px / screen_width_px) * screen_width);
                }
            } else {
                if (nc) r.right = screen_left + (start_column + nc) * dx;
                else r.right = r.left + screen_width * ref->src_width * ref->scale / screen_width_px;
                double width_px = (((double)r.right - r.left) / screen_width) * screen_width_px;
                double height_px = width_px * ref->src_height / (double)ref->src_width;
                r.bottom = r.top + (float)((height_px / screen_height_px) * screen_height);
            }

            const uint8_t region_idx = UNLIKELY(num_regions) ? layer_region_for_image(regions, num_regions, &root) : 0;
            if (region_idx) {
                const ImageLayerRegion *lr = regions + region_idx - 1;
                if (lr->horizontal) {
                    r.left += dx * lr->offset;
                    r.right += dx * lr->offset;
                } else {
                    r.top += dy * lr->offset;
                    r.bottom += dy * lr->offset;
                }
            }

            if (r.top >= screen_bottom || r.bottom <= screen_top) {
                refitr = vt_next(refitr);
                continue;
            } // not visible
            // The source rectangle can be entirely outside the image
            if (ref->src_width <= 0 || ref->src_height <= 0 || ref->src_rect.left >= 1.f || ref->src_rect.top >= 1.f) {
                refitr = vt_next(refitr);
                continue;
            }

            if (ref->z_index < ((int32_t)INT32_MIN / 2)) self->num_of_below_refs++;
            else if (ref->z_index < 0) self->num_of_negative_refs++;
            else self->num_of_positive_refs++;
            ensure_space_for(&(self->render_data), item, ImageRenderData, self->render_data.count + 1, capacity, 64, true);
            ImageRenderData *rd = self->render_data.item + self->render_data.count;
            zero_at_ptr(rd);
            rd->dest_rect = r;
            rd->src_rect = ref->src_rect;
            rd->sampling_mode = ref->sampling_mode;
            rd->sample_rect = ref->sampling_mode ? ref->sample_rect : (ImageRect){.right = 1.f, .bottom = 1.f};
            self->render_data.count++;
            rd->z_index = ref->z_index;
            rd->image_id = img->internal_id;
            rd->ref_id = ref->internal_id;
            rd->texture_id = texture_id_for_img(img);
            rd->indexed_px_sz = img->indexed_px_sz;
            rd->smooth_scroll_region = region_idx;
            if (region_idx) self->num_of_smooth_scroll_refs++;
            if (img->indexed_px_sz) {
                self->num_of_indexed_refs++;
                // The rect is in normalized device co-ordinates, so allow for rounding errors
                const float width_px = (r.right - r.left) / screen_width * screen_width_px;
                const float height_px = (r.bottom - r.top) / screen_height * screen_height_px;
                rd->is_unscaled =
                    ref->sampling_mode == SAMPLING_NEAREST || (fabsf(width_px - ref->src_width) < 0.01f && fabsf(height_px - ref->src_height) < 0.01f);
            }
            clip_to_image(rd);
            img->is_drawn = true;
            refitr = vt_next(refitr);
        }
        if (ref_removed && !vt_size(&img->refs_by_internal_id)) {
            imgitr = remove_image_itr(self, imgitr);
            continue;
        }
        if (img->is_drawn && !was_drawn && img->animation_state != ANIMATION_STOPPED && img->extra_framecnt && img->animation_duration) {
            self->has_images_needing_animation = true;
            global_state.check_for_active_animated_images = true;
        }
        imgitr = vt_next(imgitr);
    }
    if (!self->render_data.count) return false;
    // Sort visible refs in draw order (z-index, img, ref)
#define lt(a, b)                    \
    ((a)->z_index < (b)->z_index || \
     ((a)->z_index == (b)->z_index && ((a)->image_id < (b)->image_id || ((a)->image_id == (b)->image_id && a->ref_id < b->ref_id))))
    QSORT(ImageRenderData, self->render_data.item, self->render_data.count, lt);
#undef lt
    // Calculate the group counts. Refs drawn with different programs must not
    // be in the same group as programs are switched only between groups.
    i = 0;
    while (i < self->render_data.count) {
        id_type num_identical = 1, image_id = self->render_data.item[i].image_id, start = i;
        const bool is_unscaled = self->render_data.item[i].is_unscaled;
        // Refs clipped to different smooth scroll regions are drawn separately
        const uint8_t region = self->render_data.item[i].smooth_scroll_region;
        while (++i < self->render_data.count) {
            if (self->render_data.item[i].image_id != image_id || self->render_data.item[i].is_unscaled != is_unscaled ||
                self->render_data.item[i].smooth_scroll_region != region)
                break;
            num_identical++;
        }
        while (num_identical > 0) { self->render_data.item[start++].group_count = num_identical--; }
    }
    return true;
}

// }}}

// Animation {{{
#define DEFAULT_GAP 40

static Frame *
current_frame(Image *img) {
    if (img->current_frame_index > img->extra_framecnt) return NULL;
    return img->current_frame_index ? img->extra_frames + img->current_frame_index - 1 : &img->root_frame;
}

static Frame *
frame_for_id(Image *img, const uint32_t frame_id) {
    if (img->root_frame.id == frame_id) return &img->root_frame;
    for (unsigned i = 0; i < img->extra_framecnt; i++) {
        if (img->extra_frames[i].id == frame_id) return img->extra_frames + i;
    }
    return NULL;
}

static Frame *
frame_for_number(Image *img, const uint32_t frame_number) {
    switch (frame_number) {
        case 1: return &img->root_frame;
        case 0: return NULL;
        default:
            if (frame_number - 2 < img->extra_framecnt) return img->extra_frames + frame_number - 2;
            return NULL;
    }
}

static void
change_gap(Image *img, Frame *f, int32_t gap) {
    uint32_t prev_gap = f->gap;
    f->gap = MAX(0, gap);
    img->animation_duration = prev_gap < img->animation_duration ? img->animation_duration - prev_gap : 0;
    img->animation_duration += f->gap;
}

typedef struct {
    uint8_t *buf;
    bool is_4byte_aligned, is_opaque, transient;
} CoalescedFrameData;

typedef struct {
    bool needs_blending;
    uint32_t over_px_sz, under_px_sz;
    uint32_t over_width, over_height, under_width, under_height, over_offset_x, over_offset_y, under_offset_x, under_offset_y;
    uint32_t stride;
} ComposeData;

static void
copy_or_blend_row(
    uint8_t *under_row, const uint8_t *over_row, const unsigned num_px, const uint32_t under_px_sz, const uint32_t over_px_sz, const bool needs_blending) {
    if (needs_blending && over_px_sz == 4) {
        // over is straight alpha RGBA
        if (under_px_sz == 4) blend_over_straight(under_row, over_row, num_px);
        else blend_over_opaque(under_row, 3, over_row, num_px);
    } else {
        for (unsigned x = 0; x < num_px; x++) {
            uint8_t *under_px = under_row + (size_t)under_px_sz * x;
            const uint8_t *over_px = over_row + (size_t)over_px_sz * x;
            under_px[0] = over_px[0];
            under_px[1] = over_px[1];
            under_px[2] = over_px[2];
            if (under_px_sz == 4) under_px[3] = over_px_sz == 4 ? over_px[3] : 255;
        }
    }
}

static void
compose_rectangles(const ComposeData d, uint8_t *under_data, const size_t under_data_sz, const uint8_t *over_data, const size_t over_data_sz) {
    // compose two equal sized, non-overlapping rectangles at different offsets.
    // The per-row guard ensures that inconsistent geometry (offsets or
    // dimensions larger than the actual buffers) can never cause an out of
    // bounds read or write. All offset arithmetic is done in size_t to avoid
    // 32-bit overflow.
    const bool can_copy_rows = !d.needs_blending && d.over_px_sz == d.under_px_sz;
    const unsigned min_width = MIN(d.under_width, d.over_width);
    for (unsigned y = 0; y < d.under_height && y < d.over_height; y++) {
        const size_t under_off = (size_t)(y + d.under_offset_y) * d.under_px_sz * d.stride + (size_t)d.under_offset_x * d.under_px_sz;
        const size_t over_off = (size_t)(y + d.over_offset_y) * d.over_px_sz * d.stride + (size_t)d.over_offset_x * d.over_px_sz;
        if (under_off + (size_t)d.under_px_sz * min_width > under_data_sz || over_off + (size_t)d.over_px_sz * min_width > over_data_sz) break;
        uint8_t *under_row = under_data + under_off;
        const uint8_t *over_row = over_data + over_off;
        if (can_copy_rows) memcpy(under_row, over_row, (size_t)d.over_px_sz * min_width);
        else copy_or_blend_row(under_row, over_row, min_width, d.under_px_sz, d.over_px_sz, d.needs_blending);
    }
}

static void
compose(const ComposeData d, uint8_t *under_data, const size_t under_data_sz, const uint8_t *over_data, const size_t over_data_sz) {
    // The per-row guard ensures that inconsistent geometry (an overlay
    // declaring more data than it actually has, or an oversized base) can
    // never cause an out of bounds read or write. All offset arithmetic is
    // done in size_t to avoid 32-bit overflow.
    const bool can_copy_rows = !d.needs_blending && d.over_px_sz == d.under_px_sz;
    unsigned min_row_sz = d.over_offset_x < d.under_width ? d.under_width - d.over_offset_x : 0;
    min_row_sz = MIN(min_row_sz, d.over_width);
    for (unsigned y = 0; y + d.over_offset_y < d.under_height && y < d.over_height; y++) {
        const size_t under_off = (size_t)(y + d.over_offset_y) * d.under_px_sz * d.under_width + (size_t)d.under_px_sz * d.over_offset_x;
        const size_t over_off = (size_t)y * d.over_px_sz * d.over_width;
        if (under_off + (size_t)d.under_px_sz * min_row_sz > under_data_sz || over_off + (size_t)d.over_px_sz * min_row_sz > over_data_sz) break;
        uint8_t *under_row = under_data + under_off;
        const uint8_t *over_row = over_data + over_off;
        if (can_copy_rows) memcpy(under_row, over_row, (size_t)d.over_px_sz * min_row_sz);
        else copy_or_blend_row(under_row, over_row, min_row_sz, d.under_px_sz, d.over_px_sz, d.needs_blending);
    }
}

static CoalescedFrameData
get_coalesced_frame_data_standalone(const Image *img, const Frame *f, uint8_t *frame_data, const size_t frame_data_sz) {
    CoalescedFrameData ans = {0};
    ans.transient = f->transient;
    bool is_full_frame = f->width == img->width && f->height == img->height && !f->x && !f->y;
    if (is_full_frame) {
        ans.buf = frame_data;
        ans.is_4byte_aligned = f->is_4byte_aligned;
        ans.is_opaque = f->is_opaque;
        return ans;
    }
    const unsigned bytes_per_pixel = f->is_opaque ? 3 : 4;
    uint8_t *base;
    if (f->bgcolor) {
        base = malloc((size_t)img->width * img->height * bytes_per_pixel);
        if (base) {
            uint8_t *p = base;
            const uint8_t r = (f->bgcolor >> 24) & 0xff, g = (f->bgcolor >> 16) & 0xff, b = (f->bgcolor >> 8) & 0xff, a = f->bgcolor & 0xff;
            if (bytes_per_pixel == 4) {
                for (uint32_t i = 0; i < img->width * img->height; i++) {
                    *(p++) = r;
                    *(p++) = g;
                    *(p++) = b;
                    *(p++) = a;
                }
            } else {
                for (uint32_t i = 0; i < img->width * img->height; i++) {
                    *(p++) = r;
                    *(p++) = g;
                    *(p++) = b;
                }
            }
        }
    } else base = calloc((size_t)img->width * img->height, bytes_per_pixel);
    if (!base) {
        free(frame_data);
        return ans;
    }
    ComposeData d = {
        .over_px_sz = bytes_per_pixel,
        .under_px_sz = bytes_per_pixel,
        .over_width = f->width,
        .over_height = f->height,
        .over_offset_x = f->x,
        .over_offset_y = f->y,
        .under_width = img->width,
        .under_height = img->height,
        .needs_blending = f->alpha_blend && !f->is_opaque};
    compose(d, base, (size_t)img->width * img->height * bytes_per_pixel, frame_data, frame_data_sz);
    ans.buf = base;
    ans.is_4byte_aligned = bytes_per_pixel == 4 || (img->width % 4) == 0;
    ans.is_opaque = f->is_opaque;
    free(frame_data);
    return ans;
}


static CoalescedFrameData
get_coalesced_frame_data_impl(GraphicsManager *self, Image *img, const Frame *f, unsigned count) {
    CoalescedFrameData ans = {0};
    if (count > 32) return ans; // prevent stack overflows, infinite recursion
    size_t frame_data_sz;
    void *frame_data;
    if (!read_from_cache(self, img, f->id, &frame_data, &frame_data_sz)) return ans;
    if (!f->base_frame_id) return get_coalesced_frame_data_standalone(img, f, frame_data, frame_data_sz);
    Frame *base = frame_for_id(img, f->base_frame_id);
    if (!base) {
        free(frame_data);
        return ans;
    }
    CoalescedFrameData base_data = get_coalesced_frame_data_impl(self, img, base, count + 1);
    if (!base_data.buf) {
        free(frame_data);
        return ans;
    }
    ComposeData d = {
        .over_px_sz = f->is_opaque ? 3 : 4,
        .under_px_sz = base_data.is_opaque ? 3 : 4,
        .over_width = f->width,
        .over_height = f->height,
        .over_offset_x = f->x,
        .over_offset_y = f->y,
        .under_width = img->width,
        .under_height = img->height,
        .needs_blending = f->alpha_blend && !f->is_opaque};
    compose(d, base_data.buf, (size_t)img->width * img->height * d.under_px_sz, frame_data, frame_data_sz);
    free(frame_data);
    base_data.transient = base_data.transient || f->transient;
    return base_data;
}

static CoalescedFrameData
get_coalesced_frame_data(GraphicsManager *self, Image *img, const Frame *f) {
    return get_coalesced_frame_data_impl(self, img, f, 0);
}

static void
update_current_frame(GraphicsManager *self, Image *img, const CoalescedFrameData *data) {
    bool needs_load = data == NULL;
    CoalescedFrameData cfd;
    if (needs_load) {
        Frame *f = current_frame(img);
        if (f == NULL) return;
        cfd = get_coalesced_frame_data(self, img, f);
        if (!cfd.buf) {
            if (PyErr_Occurred()) PyErr_Print();
            return;
        }
        data = &cfd;
    }
    upload_to_gpu(self, img, data->is_opaque, data->is_4byte_aligned, data->buf);
    img->displayed_frame_id = current_frame(img)->id;
    if (needs_load) free(data->buf);
    img->current_frame_shown_at = monotonic();
}

static bool
reference_chain_too_large(Image *img, const Frame *frame) {
    uint32_t limit = img->width * img->height * 2;
    uint32_t drawn_area = frame->width * frame->height;
    unsigned num = 1;
    while (drawn_area < limit && num < 5) {
        if (!frame->base_frame_id || !(frame = frame_for_id(img, frame->base_frame_id))) break;
        drawn_area += frame->width * frame->height;
        num++;
    }
    return num >= 5 || drawn_area >= limit;
}

static bool
frame_chain_is_transient(Image *img, const Frame *frame) {
    // matches the recursion depth limit in get_coalesced_frame_data_impl
    unsigned num = 0;
    while (frame) {
        if (frame->transient) return true;
        if (!frame->base_frame_id || ++num > 32 || !(frame = frame_for_id(img, frame->base_frame_id))) break;
    }
    return false;
}

static Image *
handle_animation_frame_load_command(GraphicsManager *self, GraphicsCommand *g, Image *img, const uint8_t *payload, bool *is_dirty) {
    uint32_t fmt = g->format ? g->format : RGBA;
    unsigned char tt = g->transmission_type ? g->transmission_type : 'd';
    const bool is_chunked_continuation = tt == 'd' && g->handle_verb != 'f' && self->currently_loading.loading_for.image_id == img->internal_id;
    if (is_chunked_continuation) {
        INIT_CHUNKED_LOAD; // g now points to the command that started the chunked load
    }
    if (img->indexed_px_sz || fmt == INDEXED || fmt == INDEXED_ALPHA) ABRT("EINVAL", "Animation is not supported for indexed color images");
    uint32_t frame_number = g->frame_number;
    if (!frame_number || frame_number > img->extra_framecnt + 2) frame_number = img->extra_framecnt + 2;
    bool is_new_frame = frame_number == img->extra_framecnt + 2;
    g->frame_number = frame_number;
    if (!is_chunked_continuation) {
        self->currently_loading.loading_for = (const ImageAndFrame){0};
        if (g->data_width > MAX_IMAGE_DIMENSION || g->data_height > MAX_IMAGE_DIMENSION)
            ABRT("EINVAL", "Image too large, width or height greater than %u", MAX_IMAGE_DIMENSION);
        if (!initialize_load_data(self, g, img, tt, fmt, frame_number - 1)) return NULL;
    }
    LoadData *load_data = &self->currently_loading;
    img = load_image_data(self, img, g, tt, fmt, payload);
    if (!img || !load_data->loading_completed_successfully) return NULL;
    self->currently_loading.loading_for = (const ImageAndFrame){0};
    img = process_image_data(self, img, g, fmt);
    if (!img || !load_data->loading_completed_successfully) return img;

    const unsigned long bytes_per_pixel = load_data->is_opaque ? 3 : 4;
    if (load_data->data_sz < bytes_per_pixel * load_data->width * load_data->height)
        ABRT("ENODATA", "Insufficient image data %zu < %zu", load_data->data_sz, bytes_per_pixel * g->data_width * g->data_height);
    // the size of a PNG image comes from its data, which must not be told to the client when it was read from a file
    if (fmt == PNG && hides_data_errors(g) && (load_data->width > img->width || load_data->height > img->height)) {
        log_error("PNG frame of size %ux%u is larger than the image: %ux%u", load_data->width, load_data->height, img->width, img->height);
        ABRT(IMAGE_FILE_ERROR_CODE, "%s", IMAGE_FILE_ERROR_MSG);
    }
    if (load_data->width > img->width) ABRT("EINVAL", "Frame width %u larger than image width: %u", load_data->width, img->width);
    if (load_data->height > img->height) ABRT("EINVAL", "Frame height %u larger than image height: %u", load_data->height, img->height);
    if (is_new_frame && cache_size(self) + load_data->data_sz > self->storage_limit * 5) {
        remove_images(self, trim_predicate, img->internal_id);
        if (cache_size(self) + load_data->data_sz > self->storage_limit * 5) ABRT("ENOSPC", "Cache size exceeded cannot add new frames");
    }

    Frame transmitted_frame = {
        .width = load_data->width,
        .height = load_data->height,
        .x = g->x_offset,
        .y = g->y_offset,
        .is_4byte_aligned = load_data->is_4byte_aligned,
        .is_opaque = load_data->is_opaque,
        .alpha_blend = g->blend_mode != 1 && !load_data->is_opaque,
        .gap = g->gap > 0     ? g->gap
               : (g->gap < 0) ? 0
                              : DEFAULT_GAP,
        .bgcolor = g->bgcolor,
        .transient = (g->usage_hints & GRAPHICS_USAGE_HINT_TRANSIENT) != 0,
    };
    Frame *frame;
    if (is_new_frame) {
        transmitted_frame.id = ++img->frame_id_counter;
        Frame *frames = realloc(img->extra_frames, sizeof(img->extra_frames[0]) * (img->extra_framecnt + 1));
        if (!frames) ABRT("ENOMEM", "Out of memory");
        img->extra_frames = frames;
        frame = img->extra_frames + frame_number - 2;
        if (g->other_frame_number) {
            // the new frame is not counted yet, so it cannot be drawn over itself
            Frame *other_frame = frame_for_number(img, g->other_frame_number);
            if (!other_frame) ABRT("EINVAL", "No frame with number: %u found", g->other_frame_number);
            if (other_frame->base_frame_id && reference_chain_too_large(img, other_frame)) {
                // since there is a long reference chain to render this frame, make
                // it a fully coalesced key frame, for performance
                CoalescedFrameData cfd = get_coalesced_frame_data(self, img, other_frame);
                if (!cfd.buf) ABRT("EINVAL", "Failed to get data from frame referenced by frame: %u", frame_number);
                ComposeData d = {
                    .over_px_sz = transmitted_frame.is_opaque ? 3 : 4,
                    .under_px_sz = cfd.is_opaque ? 3 : 4,
                    .over_width = transmitted_frame.width,
                    .over_height = transmitted_frame.height,
                    .over_offset_x = transmitted_frame.x,
                    .over_offset_y = transmitted_frame.y,
                    .under_width = img->width,
                    .under_height = img->height,
                    .needs_blending = transmitted_frame.alpha_blend && !transmitted_frame.is_opaque};
                compose(d, cfd.buf, (size_t)img->width * img->height * d.under_px_sz, load_data->data, load_data->data_sz);
                free_load_data(load_data);
                // Transfer ownership of the coalesced frame to the load data,
                // keeping data aliased to buf so it is freed/moved as usual
                load_data->data_sz = (size_t)img->width * img->height * d.under_px_sz;
                load_data->buf = cfd.buf;
                cfd.buf = NULL;
                load_data->buf_capacity = load_data->data_sz;
                load_data->buf_used = load_data->data_sz;
                load_data->data = load_data->buf;
                transmitted_frame.width = img->width;
                transmitted_frame.height = img->height;
                transmitted_frame.x = 0;
                transmitted_frame.y = 0;
                transmitted_frame.is_4byte_aligned = cfd.is_4byte_aligned;
                transmitted_frame.is_opaque = cfd.is_opaque;
                transmitted_frame.transient = transmitted_frame.transient || cfd.transient;
            } else {
                transmitted_frame.base_frame_id = other_frame->id;
                transmitted_frame.transient = transmitted_frame.transient || frame_chain_is_transient(img, other_frame);
            }
        }
        *frame = transmitted_frame;
        img->extra_framecnt++;
        if (!add_load_data_to_cache(self, img, frame->id, frame->transient)) {
            img->extra_framecnt--;
            if (PyErr_Occurred()) PyErr_Print();
            ABRT("ENOSPC", "Failed to cache data for image frame");
        }
        img->animation_duration += frame->gap;
        if (img->animation_state == ANIMATION_LOADING) {
            self->has_images_needing_animation = true;
            global_state.check_for_active_animated_images = true;
        }
    } else {
        frame = frame_for_number(img, frame_number);
        if (!frame) ABRT("EINVAL", "No frame with number: %u found", frame_number);
        if (g->gap != 0) change_gap(img, frame, transmitted_frame.gap);
        CoalescedFrameData cfd = get_coalesced_frame_data(self, img, frame);
        if (!cfd.buf) ABRT("EINVAL", "No data associated with frame number: %u", frame_number);
        frame->transient = cfd.transient || transmitted_frame.transient;
        frame->alpha_blend = false;
        frame->base_frame_id = 0;
        frame->bgcolor = 0;
        frame->is_opaque = cfd.is_opaque;
        frame->is_4byte_aligned = cfd.is_4byte_aligned;
        frame->x = 0;
        frame->y = 0;
        frame->width = img->width;
        frame->height = img->height;
        const unsigned bytes_per_pixel = frame->is_opaque ? 3 : 4;
        ComposeData d = {
            .over_px_sz = transmitted_frame.is_opaque ? 3 : 4,
            .under_px_sz = bytes_per_pixel,
            .over_width = transmitted_frame.width,
            .over_height = transmitted_frame.height,
            .over_offset_x = transmitted_frame.x,
            .over_offset_y = transmitted_frame.y,
            .under_width = frame->width,
            .under_height = frame->height,
            .needs_blending = transmitted_frame.alpha_blend && !transmitted_frame.is_opaque};
        compose(d, cfd.buf, (size_t)frame->width * frame->height * d.under_px_sz, load_data->data, load_data->data_sz);
        // Upload before caching, the cache takes ownership of the data
        if (frame == current_frame(img)) {
            update_current_frame(self, img, &cfd);
            *is_dirty = true;
        }
        void *frame_data = cfd.buf;
        cfd.buf = NULL;
        bool added = add_to_cache(self, img, frame->id, &frame_data, (size_t)bytes_per_pixel * frame->width * frame->height, frame->transient);
        free(frame_data); // NULL if ownership was transferred to the cache
        if (!added) {
            if (PyErr_Occurred()) PyErr_Print();
            ABRT("ENOSPC", "Failed to cache data for image frame");
        }
    }
    return img;
}

#undef ABRT

static bool
promote_dependents_to_keyframes(GraphicsManager *self, Image *img, const uint32_t base_id) {
    for (unsigned i = 0; i < img->extra_framecnt; i++) {
        Frame *f = img->extra_frames + i;
        if (f->base_frame_id != base_id) continue;
        CoalescedFrameData cfd = get_coalesced_frame_data(self, img, f);
        if (!cfd.buf) return false;
        void *frame_data = cfd.buf;
        const bool transient = f->transient || cfd.transient;
        bool added = add_to_cache(self, img, f->id, &frame_data, (size_t)(cfd.is_opaque ? 3 : 4) * img->width * img->height, transient);
        free(frame_data); // NULL if ownership was transferred to the cache
        if (!added) return false;
        f->transient = transient;
        f->alpha_blend = false;
        f->base_frame_id = 0;
        f->bgcolor = 0;
        f->is_opaque = cfd.is_opaque;
        f->is_4byte_aligned = cfd.is_4byte_aligned;
        f->x = 0;
        f->y = 0;
        f->width = img->width;
        f->height = img->height;
    }
    return true;
}

static bool
dependents_fit_in_cache(GraphicsManager *self, Image *img, const uint32_t base_id, const size_t victim_sz) {
    const size_t full = (size_t)4 * img->width * img->height;
    size_t growth = 0;
    for (unsigned i = 0; i < img->extra_framecnt; i++) {
        const Frame *f = img->extra_frames + i;
        if (f->base_frame_id != base_id) continue;
        const size_t cur = (size_t)(f->is_opaque ? 3 : 4) * f->width * f->height;
        if (full > cur) growth += full - cur;
    }
    if (growth <= victim_sz) return true;
    growth -= victim_sz;
    const size_t limit = self->storage_limit * 5;
    if (cache_size(self) + growth <= limit) return true;
    remove_images(self, trim_predicate, img->internal_id);
    return cache_size(self) + growth <= limit;
}

static Image *
handle_delete_frame_command(GraphicsManager *self, const GraphicsCommand *g, bool *is_dirty) {
    if (!g->id && !g->image_number) {
        REPORT_ERROR("Delete frame data command without image id or number");
        return NULL;
    }
    Image *img = g->id ? img_by_client_id(self, g->id) : img_by_client_number(self, g->image_number);
    if (!img) {
        REPORT_ERROR("Animation command refers to non-existent image with id: %u and number: %u", g->id, g->image_number);
        return NULL;
    }
    uint32_t frame_number = MIN(img->extra_framecnt + 1, g->frame_number);
    if (!frame_number) frame_number = 1;
    if (!img->extra_framecnt) return g->delete_action == 'F' ? img : NULL;
    *is_dirty = true;
    bool remove_root = frame_number == 1;
    uint32_t removed_gap = 0;
    const uint32_t victim_id = remove_root ? img->root_frame.id : img->extra_frames[frame_number - 2].id;
    const Frame *victim = remove_root ? &img->root_frame : img->extra_frames + frame_number - 2;
    const size_t victim_sz = (size_t)(victim->is_opaque ? 3 : 4) * victim->width * victim->height;
    if (!dependents_fit_in_cache(self, img, victim_id, victim_sz) || !promote_dependents_to_keyframes(self, img, victim_id)) {
        if (PyErr_Occurred()) PyErr_Print();
        REPORT_ERROR("Failed to preserve frames that depend on deleted frame: %u", frame_number);
        return NULL;
    }
    if (remove_root) {
        remove_from_cache(self, img, img->root_frame.id);
        if (PyErr_Occurred()) PyErr_Print();
        removed_gap = img->root_frame.gap;
        img->root_frame = img->extra_frames[0];
    }
    unsigned removed_idx = remove_root ? 0 : frame_number - 2;
    if (!remove_root) {
        removed_gap = img->extra_frames[removed_idx].gap;
        remove_from_cache(self, img, img->extra_frames[removed_idx].id);
    }
    img->animation_duration = removed_gap < img->animation_duration ? img->animation_duration - removed_gap : 0;
    if (PyErr_Occurred()) PyErr_Print();
    if (removed_idx < img->extra_framecnt - 1)
        memmove(img->extra_frames + removed_idx, img->extra_frames + removed_idx + 1, sizeof(img->extra_frames[0]) * (img->extra_framecnt - 1 - removed_idx));
    img->extra_framecnt--;
    if (img->current_frame_index > img->extra_framecnt) {
        img->current_frame_index = img->extra_framecnt;
        update_current_frame(self, img, NULL);
        return NULL;
    }
    const unsigned removed_index = remove_root ? 0 : removed_idx + 1;
    if (img->current_frame_index > removed_index) img->current_frame_index--;
    else if (img->current_frame_index == removed_index) update_current_frame(self, img, NULL);
    return NULL;
}

static void
handle_animation_control_command(GraphicsManager *self, bool *is_dirty, const GraphicsCommand *g, Image *img) {
    if (g->frame_number) {
        uint32_t frame_idx = g->frame_number - 1;
        if (frame_idx <= img->extra_framecnt) {
            Frame *f = frame_idx ? img->extra_frames + frame_idx - 1 : &img->root_frame;
            if (g->gap) change_gap(img, f, g->gap);
        }
    }
    if (g->other_frame_number) {
        uint32_t frame_idx = g->other_frame_number - 1;
        if (frame_idx != img->current_frame_index && frame_idx <= img->extra_framecnt) {
            img->current_frame_index = frame_idx;
            *is_dirty = true;
            update_current_frame(self, img, NULL);
        }
    }
    if (g->animation_state) {
        AnimationState old_state = img->animation_state;
        switch (g->animation_state) {
            case 1: img->animation_state = ANIMATION_STOPPED; break;
            case 2: img->animation_state = ANIMATION_LOADING; break;
            case 3: img->animation_state = ANIMATION_RUNNING; break;
            default: break;
        }
        if (img->animation_state == ANIMATION_STOPPED) {
            img->current_loop = 0;
        } else {
            if (old_state == ANIMATION_STOPPED) {
                img->current_frame_shown_at = monotonic();
                img->is_drawn = true;
            }
            self->has_images_needing_animation = true;
            global_state.check_for_active_animated_images = true;
        }
        img->current_loop = 0;
    }
    if (g->loop_count) {
        img->max_loops = g->loop_count - 1;
        global_state.check_for_active_animated_images = true;
    }
}

static bool
image_is_animatable(const Image *img) {
    return img->animation_state != ANIMATION_STOPPED && img->extra_framecnt && img->is_drawn && img->animation_duration &&
           (!img->max_loops || img->current_loop < img->max_loops);
}

bool
scan_active_animations(GraphicsManager *self, const monotonic_t now, monotonic_t *minimum_gap, bool os_window_context_set) {
    bool dirtied = false;
    *minimum_gap = MONOTONIC_T_MAX;
    if (!self->has_images_needing_animation) return dirtied;
    self->has_images_needing_animation = false;
    self->context_made_current_for_this_command = os_window_context_set;
    iter_images(self) {
        Image *img = i.data->val;
        if (image_is_animatable(img)) {
            Frame *f = current_frame(img);
            if (f) {
                self->has_images_needing_animation = true;
                monotonic_t next_frame_at = img->current_frame_shown_at + ms_to_monotonic_t(f->gap);
                if (now >= next_frame_at) {
                    do {
                        uint32_t next = (img->current_frame_index + 1) % (img->extra_framecnt + 1);
                        if (!next) {
                            if (img->animation_state == ANIMATION_LOADING) goto skip_image;
                            if (++img->current_loop >= img->max_loops && img->max_loops) goto skip_image;
                        }
                        img->current_frame_index = next;
                    } while (!current_frame(img)->gap);
                    dirtied = true;
                    update_current_frame(self, img, NULL);
                    f = current_frame(img);
                    next_frame_at = img->current_frame_shown_at + ms_to_monotonic_t(f->gap);
                }
                if (next_frame_at > now && next_frame_at - now < *minimum_gap) *minimum_gap = next_frame_at - now;
            }
        }
    skip_image:;
    }
    return dirtied;
}
// }}}

// {{{ composition a=c
static void
cfd_free(CoalescedFrameData *p) {
    free((p)->buf);
    p->buf = NULL;
}

// The image becomes one that was transmitted without an id or number: no
// command can refer to it, and it is freed once it has no placements.
static void
remove_image_id(GraphicsManager *self, bool *is_dirty, Image *img) {
    // Unicode placeholders find their images by id
    iter_refs(img) if (i.data->val->is_virtual_ref) return;
    // the rest of an upload cannot refer to the image
    if (self->currently_loading.loading_for.image_id == img->internal_id) free_load_data(&self->currently_loading);
    for (ref_map_itr ri = vt_first(&img->refs_by_internal_id); !vt_is_end(ri);) {
        ImageRef *ref = ri.data->val;
        // those of virtual placements that are gone, which are no longer rendered
        if (is_cell_image(ref)) {
            ri = vt_erase_itr(&img->refs_by_internal_id, ri);
            free(ref);
            set_layers_dirty(self);
            *is_dirty = true;
        } else {
            ref->client_id = 0; // images without an id have no placement ids
            ri = vt_next(ri);
        }
    }
    if (!vt_size(&img->refs_by_internal_id)) {
        remove_image(self, img);
        *is_dirty = true;
        return;
    }
    if (img->client_id) vt_erase(&self->images_by_client_id, img->client_id);
    img->client_id = 0;
    img->client_number = 0;
}

static void
handle_compose_command(GraphicsManager *self, bool *is_dirty, const GraphicsCommand *g, Image *img) {
    if (img->indexed_px_sz) {
        set_command_failed_response("EINVAL", "Composition is not supported for indexed color images");
        return;
    }
    Frame *src_frame = frame_for_number(img, g->frame_number);
    if (!src_frame) {
        set_command_failed_response("ENOENT", "No source frame number %u exists in image id: %u", g->frame_number, img->client_id);
        return;
    }
    Frame *dest_frame = frame_for_number(img, g->other_frame_number);
    if (!dest_frame) {
        set_command_failed_response("ENOENT", "No destination frame number %u exists in image id: %u", g->other_frame_number, img->client_id);
        return;
    }
    // Use uint64_t to avoid overflow when testing for validity. All dimensions are 32bit numbers.
    const uint64_t width = g->width ? g->width : img->width;
    const uint64_t height = g->height ? g->height : img->height;
    const uint64_t dest_x = g->x_offset, dest_y = g->y_offset, src_x = g->cell_x_offset, src_y = g->cell_y_offset;
    if (dest_x + width > img->width || dest_y + height > img->height) {
        set_command_failed_response("EINVAL", "The destination rectangle is out of bounds");
        return;
    }
    if (src_x + width > img->width || src_y + height > img->height) {
        set_command_failed_response("EINVAL", "The source rectangle is out of bounds");
        return;
    }
    if (src_frame == dest_frame) {
        bool x_overlaps = MAX(src_x, dest_x) < (MIN(src_x, dest_x) + width);
        bool y_overlaps = MAX(src_y, dest_y) < (MIN(src_y, dest_y) + height);
        if (x_overlaps && y_overlaps) {
            set_command_failed_response("EINVAL", "The source and destination rectangles overlap and the src and destination frames are the same");
            return;
        }
    }

    RAII_CoalescedFrameData(src_data, get_coalesced_frame_data(self, img, src_frame));
    if (!src_data.buf) {
        set_command_failed_response("EINVAL", "Failed to get data for src frame: %u", g->frame_number - 1);
        return;
    }
    RAII_CoalescedFrameData(dest_data, get_coalesced_frame_data(self, img, dest_frame));
    if (!dest_data.buf) {
        set_command_failed_response("EINVAL", "Failed to get data for destination frame: %u", g->other_frame_number - 1);
        return;
    }
    ComposeData d = {
        .over_px_sz = src_data.is_opaque ? 3 : 4,
        .under_px_sz = dest_data.is_opaque ? 3 : 4,
        .needs_blending = !g->compose_mode && !src_data.is_opaque,
        .over_offset_x = src_x,
        .over_offset_y = src_y,
        .under_offset_x = dest_x,
        .under_offset_y = dest_y,
        .over_width = width,
        .over_height = height,
        .under_width = width,
        .under_height = height,
        .stride = img->width};
    compose_rectangles(d, dest_data.buf, (size_t)img->width * img->height * d.under_px_sz, src_data.buf, (size_t)img->width * img->height * d.over_px_sz);
    bool transient = src_data.transient || dest_data.transient;
    // Upload before caching, the cache takes ownership of the data
    const bool is_current_frame = (g->other_frame_number - 1) == img->current_frame_index;
    *is_dirty = is_current_frame;
    if (is_current_frame) update_current_frame(self, img, &dest_data);
    const size_t dest_sz = ((size_t)(dest_data.is_opaque ? 3 : 4)) * img->width * img->height;
    void *dest_buf = dest_data.buf;
    dest_data.buf = NULL;
    if (!add_to_cache(self, img, dest_frame->id, &dest_buf, dest_sz, transient)) {
        free(dest_buf);
        if (PyErr_Occurred()) PyErr_Print();
        set_command_failed_response("ENOSPC", "Failed to store image data in cache");
    } else {
        // The frame is now a fully coalesced frame. Commit its descriptor only
        // after the matching data has been accepted by the cache.
        dest_frame->x = 0;
        dest_frame->y = 0;
        dest_frame->width = img->width;
        dest_frame->height = img->height;
        dest_frame->base_frame_id = 0;
        dest_frame->bgcolor = 0;
        dest_frame->is_opaque = dest_data.is_opaque;
        dest_frame->is_4byte_aligned = dest_data.is_4byte_aligned;
        dest_frame->alpha_blend = false;
        dest_frame->transient = transient;
    }
}
// }}}

// Image lifetime/scrolling {{{

static ref_map_itr
remove_ref_itr(Image *img, ref_map_itr x) {
    free(x.data->val);
    return vt_erase_itr(&img->refs_by_internal_id, x);
}


static void
remove_ref(Image *img, ImageRef *ref) {
    ref_map_itr i = vt_get(&img->refs_by_internal_id, ref->internal_id);
    if (vt_is_end(i)) return;
    remove_ref_itr(img, i);
}

static void
filter_refs(
    GraphicsManager *self,
    const void *data,
    bool free_images,
    bool (*filter_func)(const ImageRef *, Image *, const void *, CellPixelSize),
    CellPixelSize cell,
    bool only_first_image,
    bool free_only_matched) {
    for (image_map_itr ii = vt_first(&self->images_by_internal_id); !vt_is_end(ii);) {
        Image *img = ii.data->val;
        bool matched = false;
        for (ref_map_itr ri = vt_first(&img->refs_by_internal_id); !vt_is_end(ri);) {
            ImageRef *ref = ri.data->val;
            if (filter_func(ref, img, data, cell)) {
                ri = remove_ref_itr(img, ri);
                set_layers_dirty(self);
                matched = true;
            } else ri = vt_next(ri);
        }
        if ((!free_only_matched || matched) && !vt_size(&img->refs_by_internal_id) && (free_images || img->client_id == 0)) ii = remove_image_itr(self, ii);
        else ii = vt_next(ii);
        if (only_first_image && matched) break;
    }
}


static void
modify_refs(GraphicsManager *self, const void *data, bool (*filter_func)(ImageRef *, Image *, const void *, CellPixelSize), CellPixelSize cell) {
    for (image_map_itr ii = vt_first(&self->images_by_internal_id); !vt_is_end(ii);) {
        Image *img = ii.data->val;
        for (ref_map_itr ri = vt_first(&img->refs_by_internal_id); !vt_is_end(ri);) {
            ImageRef *ref = ri.data->val;
            if (filter_func(ref, img, data, cell)) ri = remove_ref_itr(img, ri);
            else ri = vt_next(ri);
        }
        if (!vt_size(&img->refs_by_internal_id) && img->client_id == 0 && img->client_number == 0) {
            // references have all scrolled off the history buffer and the image has no way to reference it
            // to create new references so remove it.
            ii = remove_image_itr(self, ii);
        } else ii = vt_next(ii);
    }
}


static bool
scroll_filter_func(ImageRef *ref, Image UNUSED *img, const void *data, CellPixelSize cell UNUSED) {
    if (ref->is_virtual_ref) return false;
    ScrollData *d = (ScrollData *)data;
    // A reverse scroll that does not pull lines back from the history leaves the history in place
    if (d->amt > 0 && !d->scroll_history && ref->start_row + (int32_t)ref->effective_num_rows <= 0) return false;
    ref->start_row += d->amt;
    // A cell image is tied to the placeholders on its line, which are lost when
    // the line is scrolled off the bottom, so the ref must not come back on a
    // later forward scroll.
    if (is_cell_image(ref) && ref->start_row > (int32_t)d->margin_bottom) return true;
    return ref->start_row + (int32_t)ref->effective_num_rows <= d->limit;
}

static bool
ref_within_region(const ImageRef *ref, index_type margin_top, index_type margin_bottom) {
    return ref->start_row >= (int32_t)margin_top && ref->start_row + (int32_t)ref->effective_num_rows - 1 <= (int32_t)margin_bottom;
}

static bool
ref_outside_region(const ImageRef *ref, index_type margin_top, index_type margin_bottom) {
    return ref->start_row + (int32_t)ref->effective_num_rows <= (int32_t)margin_top || ref->start_row > (int32_t)margin_bottom;
}

static float
src_pixels_per_screen_pixel(const ImageRef *ref, CellPixelSize cell) {
    // The vertical scale factor mapping pixels in the destination rectangle on
    // the screen to pixels in the source rectangle. Must match the dest rect
    // calculation used for rendering in grman_update_layers().
    float dest_height_px;
    if (ref->num_rows) dest_height_px = (float)(ref->num_rows * cell.height) - (float)ref->cell_y_offset;
    else if (ref->num_cols && ref->src_width > 0) {
        float dest_width_px = (float)(ref->num_cols * cell.width) - (float)ref->cell_x_offset;
        dest_height_px = dest_width_px * ref->src_height / ref->src_width;
    } else return 1.f / ref->scale; // rendered at native size
    return dest_height_px > 0 ? ref->src_height / dest_height_px : 1.f;
}

static bool
clip_ref_to_rows(ImageRef *ref, Image *img, int32_t top, int32_t bottom, bool clip_top, bool clip_bottom, CellPixelSize cell) {
    // Clip the image to the rows [top, bottom], only at the top or bottom as
    // specified. Returns true if nothing of the image is left.
    if ((clip_top && ref->start_row + (int32_t)ref->effective_num_rows <= top) || (clip_bottom && ref->start_row > bottom)) return true;
    uint32_t clipped_rows;
    float clip_amt;
    const float scale = src_pixels_per_screen_pixel(ref, cell);
    if (clip_top && ref->start_row < top) {
        // image moved up
        clipped_rows = top - ref->start_row;
        clip_amt = scale * (float)(cell.height * clipped_rows - ref->cell_y_offset);
        if (ref->src_height <= clip_amt) return true;
        ref->src_y += clip_amt;
        ref->src_height -= clip_amt;
        ref->effective_num_rows -= clipped_rows;
        if (ref->num_rows) ref->num_rows -= clipped_rows;
        ref->cell_y_offset = ref->placed.y_offset = 0;
        update_src_rect(ref, img);
        ref->start_row += clipped_rows;
    }
    if (clip_bottom && ref->start_row + (int32_t)ref->effective_num_rows - 1 > bottom) {
        // image moved down
        clipped_rows = ref->start_row + ref->effective_num_rows - 1 - bottom;
        // the last row may be only partially covered by the image,
        // so calculate the clip amount from the height that remains visible
        float visible_height_px = (float)(cell.height * (ref->effective_num_rows - clipped_rows)) - (float)ref->cell_y_offset;
        float new_src_height = scale * visible_height_px;
        if (new_src_height <= 0) return true;
        clip_amt = ref->src_height - new_src_height;
        if (clip_amt > 0) ref->src_height -= clip_amt;
        ref->effective_num_rows -= clipped_rows;
        if (ref->num_rows) ref->num_rows -= clipped_rows;
        update_src_rect(ref, img);
    }
    return false;
}

static bool
scroll_filter_margins_func(ImageRef *ref, Image *img, const void *data, CellPixelSize cell) {
    if (ref->is_virtual_ref) return false;
    ScrollData *d = (ScrollData *)data;
    // Lines scrolled out of a region at the top of the screen still enter the history and
    // lines popped from the history move it down, so a cell image whose line is in the
    // history moves with it.
    if (d->scroll_history && is_cell_image(ref) && ref->start_row + (int32_t)ref->effective_num_rows <= 0) {
        ref->start_row += d->amt;
        return ref->start_row + (int32_t)ref->effective_num_rows <= d->limit;
    }
    if (ref_within_region(ref, d->margin_top, d->margin_bottom)) {
        ref->start_row += d->amt;
        if (ref_outside_region(ref, d->margin_top, d->margin_bottom)) return true;
        // Clip the image if scrolling has resulted in part of it being outside the page area
        if (clip_ref_to_rows(ref, img, d->margin_top, d->margin_bottom, true, true, cell)) return true;
        return ref_outside_region(ref, d->margin_top, d->margin_bottom);
    }
    return false;
}

void
grman_scroll_images(GraphicsManager *self, const ScrollData *data, CellPixelSize cell) {
    if (vt_size(&self->images_by_internal_id)) {
        set_layers_dirty(self);
        modify_refs(self, data, data->has_margins ? scroll_filter_margins_func : scroll_filter_func, cell);
    }
}

static float
src_pixels_per_screen_pixel_x(const ImageRef *ref, CellPixelSize cell) {
    // The horizontal scale factor mapping pixels in the destination rectangle
    // on the screen to pixels in the source rectangle. Must match the dest
    // rect calculation used for rendering in grman_update_layers().
    float dest_width_px;
    if (ref->num_cols) dest_width_px = (float)(ref->num_cols * cell.width) - (float)ref->cell_x_offset;
    else if (ref->num_rows && ref->src_height > 0) {
        float dest_height_px = (float)(ref->num_rows * cell.height) - (float)ref->cell_y_offset;
        dest_width_px = dest_height_px * ref->src_width / ref->src_height;
    } else return 1.f / ref->scale; // rendered at native size
    return dest_width_px > 0 ? ref->src_width / dest_width_px : 1.f;
}

static bool
clip_ref_to_columns(ImageRef *ref, Image *img, int32_t left, int32_t right, bool clip_left, bool clip_right, CellPixelSize cell) {
    // Clip the image to the columns [left, right], only on the left or right
    // as specified. Returns true if nothing of the image is left.
    if ((clip_left && ref->start_column + (int32_t)ref->effective_num_cols <= left) || (clip_right && ref->start_column > right)) return true;
    const float scale = src_pixels_per_screen_pixel_x(ref, cell);
    if (clip_left && ref->start_column < left) {
        const uint32_t clipped_cols = left - ref->start_column;
        const float clip_amt = scale * (float)(cell.width * clipped_cols - ref->cell_x_offset);
        if (ref->src_width <= clip_amt) return true;
        ref->src_x += clip_amt;
        ref->src_width -= clip_amt;
        ref->effective_num_cols -= clipped_cols;
        if (ref->num_cols) ref->num_cols -= clipped_cols;
        ref->cell_x_offset = ref->placed.x_offset = 0;
        update_src_rect(ref, img);
        ref->start_column += clipped_cols;
    }
    if (clip_right && ref->start_column + (int32_t)ref->effective_num_cols - 1 > right) {
        const uint32_t clipped_cols = ref->start_column + ref->effective_num_cols - 1 - right;
        // the last column may be only partially covered by the image, so
        // calculate the clip amount from the width that remains visible
        const float visible_width_px = (float)(cell.width * (ref->effective_num_cols - clipped_cols)) - (float)ref->cell_x_offset;
        const float new_src_width = scale * visible_width_px;
        if (new_src_width <= 0) return true;
        if (new_src_width < ref->src_width) ref->src_width = new_src_width;
        ref->effective_num_cols -= clipped_cols;
        if (ref->num_cols) ref->num_cols -= clipped_cols;
        update_src_rect(ref, img);
    }
    return false;
}

static bool
smooth_scroll_filter_func(ImageRef *ref, Image UNUSED *img, const void *data, CellPixelSize cell UNUSED) {
    // Images are positioned relative to their parent, so move only images without one
    if (ref->is_virtual_ref || ref->parent.img) return false;
    const SmoothScrollImageData *d = data;
    const int32_t rows = (int32_t)ref->effective_num_rows, cols = (int32_t)ref->effective_num_cols;
    if (ref->smooth_scroll_region != d->region_id) {
        if (ref->smooth_scroll_region) return false; // moving with another region
        if (d->uses_history) {
            // The scrollback is the overflow buffer above the full width
            // rectangle and moves with its rows, as do the images in it
            if (ref->start_row >= d->bottom) return false;
        } else if (!image_in_smooth_scroll_region(
                       ref->start_row, ref->start_column, MAX(1, rows), MAX(1, cols), d->horizontal, d->left, d->top, d->right, d->bottom))
            return false;
    }
    int32_t *pos = d->horizontal ? &ref->start_column : &ref->start_row;
    *pos += d->amt;
    const int32_t limit = *pos + (d->horizontal ? cols : rows);
    if (*pos >= d->after_limit) return true;
    if (d->uses_history) {
        if (limit <= d->history_limit) return true;
        // Images in the scrollback that are not next to the rectangle are no longer drawn with it
        ref->smooth_scroll_region = limit > d->before_limit ? d->region_id : 0;
        return false;
    }
    if (limit <= d->before_limit) return true;
    ref->smooth_scroll_region = d->region_id;
    return false;
}

void
grman_smooth_scroll_images(GraphicsManager *self, const SmoothScrollImageData *data, CellPixelSize cell) {
    if (vt_size(&self->images_by_internal_id)) {
        set_layers_dirty(self);
        modify_refs(self, data, smooth_scroll_filter_func, cell);
    }
}

typedef struct SmoothScrollReleaseData {
    uint32_t region_id;
    int32_t left, top, right, bottom;
    bool horizontal, clip_before;
} SmoothScrollReleaseData;

static bool
smooth_scroll_release_filter_func(ImageRef *ref, Image *img, const void *data, CellPixelSize cell) {
    const SmoothScrollReleaseData *d = data;
    if (ref->smooth_scroll_region != d->region_id) {
        // Images that have not moved yet also move with the region when they
        // are in its rectangle, see layer_region_for_image()
        if (ref->smooth_scroll_region || ref->is_virtual_ref || ref->parent.img) return false;
        if (!image_in_smooth_scroll_region(
                ref->start_row,
                ref->start_column,
                MAX(1, (int32_t)ref->effective_num_rows),
                MAX(1, (int32_t)ref->effective_num_cols),
                d->horizontal,
                d->left,
                d->top,
                d->right,
                d->bottom))
            return false;
    }
    ref->smooth_scroll_region = 0;
    if (d->horizontal) return clip_ref_to_columns(ref, img, d->left, d->right - 1, d->clip_before, true, cell);
    return clip_ref_to_rows(ref, img, d->top, d->bottom - 1, d->clip_before, true, cell);
}

void
grman_smooth_scroll_release_images(
    GraphicsManager *self,
    uint32_t region_id,
    int32_t left,
    int32_t top,
    int32_t right,
    int32_t bottom,
    bool horizontal,
    bool clip_before,
    CellPixelSize cell) {
    // The images moving with the region are no longer moving with it, clip
    // them to its rectangle as the overflow buffers they extend into are discarded
    if (vt_size(&self->images_by_internal_id)) {
        set_layers_dirty(self);
        const SmoothScrollReleaseData d = {
            .region_id = region_id, .left = left, .top = top, .right = right, .bottom = bottom, .horizontal = horizontal, .clip_before = clip_before};
        modify_refs(self, &d, smooth_scroll_release_filter_func, cell);
    }
}

bool
grman_has_any_images(GraphicsManager *self) {
    return vt_size(&self->images_by_internal_id) > 0;
}

typedef struct CellImageRowsFilterData {
    int32_t top, bottom;
    const CellImageRegionRows *kept;
    unsigned num_kept;
} CellImageRowsFilterData;

static bool
cell_image_row_filter_func(const ImageRef *ref, Image UNUSED *img, const void *data, CellPixelSize cell UNUSED) {
    if (ref->is_virtual_ref || !is_cell_image(ref)) return false;
    const CellImageRowsFilterData *d = data;
    if (!ref_within_region(ref, d->top, d->bottom)) return false;
    if (ref->smooth_scroll_region) {
        // Cell images in the overflow buffers of a region are created from
        // the cells of those buffers, not from the cells of the screen
        for (unsigned i = 0; i < d->num_kept; i++) {
            const CellImageRegionRows *r = d->kept + i;
            if (r->id == ref->smooth_scroll_region) return r->top <= ref->start_row && ref->start_row < r->bottom;
        }
    }
    return true;
}

static bool
cell_image_filter_func(const ImageRef *ref, Image UNUSED *img, const void *data UNUSED, CellPixelSize cell UNUSED) {
    return !ref->is_virtual_ref && is_cell_image(ref);
}

// Remove cell images within the given rows, except the ones moving with the
// regions in kept that are outside the rows of their region.
void
grman_remove_cell_images(GraphicsManager *self, int32_t top, int32_t bottom, const CellImageRegionRows *kept, unsigned num_kept) {
    CellPixelSize dummy = {0};
    const CellImageRowsFilterData data = {.top = top, .bottom = bottom, .kept = kept, .num_kept = num_kept};
    filter_refs(self, &data, false, cell_image_row_filter_func, dummy, false, true);
}

typedef struct CellImageRowSetFilterData {
    int32_t first_row;
    uint32_t num_rows;
    const uint8_t *rows;
} CellImageRowSetFilterData;

static bool
cell_image_row_set_filter_func(const ImageRef *ref, Image UNUSED *img, const void *data, CellPixelSize cell UNUSED) {
    if (ref->is_virtual_ref || !is_cell_image(ref)) return false;
    const CellImageRowSetFilterData *d = data;
    // Same as removing the cell images within each row of the set with
    // grman_remove_cell_images(), with no regions to keep, in a single pass
    if (ref->effective_num_rows > 1 || ref->start_row < d->first_row) return false;
    const int64_t idx = (int64_t)ref->start_row - d->first_row;
    return idx < d->num_rows && d->rows[idx];
}

// Remove the cell images within the rows first_row + i for which rows[i] is
// non-zero, see grman_remove_cell_images()
void
grman_remove_cell_images_in_rows(GraphicsManager *self, int32_t first_row, uint32_t num_rows, const uint8_t *rows) {
    CellPixelSize dummy = {0};
    const CellImageRowSetFilterData data = {.first_row = first_row, .num_rows = num_rows, .rows = rows};
    filter_refs(self, &data, false, cell_image_row_set_filter_func, dummy, false, true);
}

typedef struct RegionCellImageFilterData {
    int32_t row;
    uint32_t region_id;
} RegionCellImageFilterData;

static bool
region_cell_image_filter_func(const ImageRef *ref, Image UNUSED *img, const void *data, CellPixelSize cell UNUSED) {
    const RegionCellImageFilterData *d = data;
    return !ref->is_virtual_ref && is_cell_image(ref) && ref->smooth_scroll_region == d->region_id && ref->start_row == d->row;
}

// Remove the cell images in the row that are moving with the smooth scroll region
void
grman_remove_region_cell_images(GraphicsManager *self, int32_t row, uint32_t region_id) {
    CellPixelSize dummy = {0};
    const RegionCellImageFilterData data = {.row = row, .region_id = region_id};
    filter_refs(self, &data, false, region_cell_image_filter_func, dummy, false, true);
}

void
grman_remove_all_cell_images(GraphicsManager *self) {
    CellPixelSize dummy = {0};
    filter_refs(self, NULL, false, cell_image_filter_func, dummy, false, true);
}


typedef struct PositionFilterData {
    const GraphicsManager *self;
    // The cell, starting from one, that the placements must intersect
    uint32_t x, y;
    int32_t z_index;
} PositionFilterData;

// The cell the placement starts in, following its parents. Returns false if one of them is gone, for
// example, because it was just deleted, the placement must then be deleted as well.
static bool
position_of_placement(const GraphicsManager *self, const ImageRef *ref, int32_t *start_row, int32_t *start_column) {
    if (ref->parent.img) {
        bool has_virtual_ancestor;
        RootPlacement root;
        if (resolve_parent_offset(self, ref, start_row, start_column, &has_virtual_ancestor, &root)) return true;
        if (!has_virtual_ancestor) return false;
        // it is not displayed as there are no placeholders for its ancestor
    }
    *start_row = ref->start_row;
    *start_column = ref->start_column;
    return true;
}

static bool
clear_filter_func(const ImageRef *ref, Image UNUSED *img, const void *data, CellPixelSize cell UNUSED) {
    if (ref->is_virtual_ref) return false;
    int32_t row, column;
    if (!position_of_placement(((const PositionFilterData *)data)->self, ref, &row, &column)) return true;
    return row + (int32_t)ref->effective_num_rows > 0;
}

static bool
clear_filter_func_noncell(const ImageRef *ref, Image *img, const void *data, CellPixelSize cell) {
    return !is_cell_image(ref) && clear_filter_func(ref, img, data, cell);
}

static bool
clear_all_filter_func(const ImageRef *ref UNUSED, Image UNUSED *img, const void UNUSED *data, CellPixelSize cell UNUSED) {
    if (ref->is_virtual_ref) return false;
    return true;
}

void
grman_clear(GraphicsManager *self, bool all, CellPixelSize cell) {
    const PositionFilterData d = {.self = self};
    filter_refs(self, &d, true, all ? clear_all_filter_func : clear_filter_func, cell, false, false);
}

static bool
id_filter_func(const ImageRef *ref, Image *img, const void *data, CellPixelSize cell UNUSED) {
    const GraphicsCommand *g = data;
    if (g->id && img->client_id == g->id) return !g->placement_id || ref->client_id == g->placement_id;
    return false;
}

static bool
id_range_filter_func(const ImageRef *ref UNUSED, Image *img, const void *data, CellPixelSize cell UNUSED) {
    const GraphicsCommand *g = data;
    return img->client_id && g->x_offset <= img->client_id && img->client_id <= g->y_offset;
}


static bool
contains_cell(uint32_t cell, int32_t start, uint32_t num) {
    // cell starts from one
    return start <= (int32_t)cell - 1 && (int32_t)cell - 1 < (int32_t)(start + num);
}

static bool
x_filter_func(const ImageRef *ref, Image UNUSED *img, const void *data, CellPixelSize cell UNUSED) {
    if (ref->is_virtual_ref || is_cell_image(ref)) return false;
    const PositionFilterData *d = data;
    int32_t row, column;
    return !position_of_placement(d->self, ref, &row, &column) || contains_cell(d->x, column, ref->effective_num_cols);
}

static bool
y_filter_func(const ImageRef *ref, Image UNUSED *img, const void *data, CellPixelSize cell UNUSED) {
    if (ref->is_virtual_ref || is_cell_image(ref)) return false;
    const PositionFilterData *d = data;
    int32_t row, column;
    return !position_of_placement(d->self, ref, &row, &column) || contains_cell(d->y, row, ref->effective_num_rows);
}

static bool
z_filter_func(const ImageRef *ref, Image UNUSED *img, const void *data, CellPixelSize cell UNUSED) {
    if (ref->is_virtual_ref || is_cell_image(ref)) return false;
    return ref->z_index == ((const PositionFilterData *)data)->z_index;
}


static bool
point_filter_func(const ImageRef *ref, Image UNUSED *img, const void *data, CellPixelSize cell UNUSED) {
    if (ref->is_virtual_ref || is_cell_image(ref)) return false;
    const PositionFilterData *d = data;
    int32_t row, column;
    return !position_of_placement(d->self, ref, &row, &column) ||
           (contains_cell(d->x, column, ref->effective_num_cols) && contains_cell(d->y, row, ref->effective_num_rows));
}

static bool
point3d_filter_func(const ImageRef *ref, Image *img, const void *data, CellPixelSize cell) {
    return z_filter_func(ref, img, data, cell) && point_filter_func(ref, img, data, cell);
}


static void
handle_delete_command(GraphicsManager *self, const GraphicsCommand *g, Cursor *c, bool *is_dirty, CellPixelSize cell) {
    if (self->currently_loading.loading_for.image_id) free_load_data(&self->currently_loading);
    PositionFilterData d = {.self = self, .x = g->x_offset, .y = g->y_offset, .z_index = g->z_index};
    if (!g->placement_id) {
        // special case freeing of images with no refs by id or number as
        // filter_refs doesnt handle this
        Image *img = NULL;
        switch (g->delete_action) {
            case 'I': img = img_by_client_id(self, g->id); break;
            case 'N': img = img_by_client_number(self, g->image_number); break;
            case 'R': {
                for (image_map_itr ii = vt_first(&self->images_by_internal_id); !vt_is_end(ii);) {
                    img = ii.data->val;
                    if (id_range_filter_func(NULL, img, g, cell) && !vt_size(&img->refs_by_internal_id)) ii = remove_image_itr(self, ii);
                    else ii = vt_next(ii);
                }
            }
                img = NULL;
                break;
        }
        if (img && !vt_size(&img->refs_by_internal_id)) {
            remove_image(self, img);
            goto end;
        }
    }
    switch (g->delete_action) {
#define I(u, data, func)                                                     \
    filter_refs(self, data, g->delete_action == u, func, cell, false, true); \
    *is_dirty = true;                                                        \
    break
#define D(l, u, data, func) \
    case l:                 \
    case u: I(u, data, func)
#define G(l, u, func) D(l, u, g, func)
        case 0:
            D('a', 'A', &d, clear_filter_func_noncell);
            G('i', 'I', id_filter_func);
            G('r', 'R', id_range_filter_func);
            D('p', 'P', &d, point_filter_func);
            D('q', 'Q', &d, point3d_filter_func);
            D('x', 'X', &d, x_filter_func);
            D('y', 'Y', &d, y_filter_func);
            D('z', 'Z', &d, z_filter_func);
        case 'c':
        case 'C':
            d.x = c->x + 1;
            d.y = c->y + 1;
            I('C', &d, point_filter_func);
        case 'n':
        case 'N': {
            Image *img = img_by_client_number(self, g->image_number);
            if (img) {
                for (ref_map_itr ri = vt_first(&img->refs_by_internal_id); !vt_is_end(ri);) {
                    ImageRef *ref = ri.data->val;
                    if (!g->placement_id || g->placement_id == ref->client_id) {
                        ri = remove_ref_itr(img, ri);
                        set_layers_dirty(self);
                    } else ri = vt_next(ri);
                }
                if (!vt_size(&img->refs_by_internal_id) && (g->delete_action == 'N' || img->client_id == 0)) remove_image(self, img);
            }
        } break;
        case 'f':
        case 'F': {
            Image *img = handle_delete_frame_command(self, g, is_dirty);
            if (img != NULL) {
                remove_image(self, img);
                *is_dirty = true;
            }
            break;
        }
        default: REPORT_ERROR("Unknown graphics command delete action: %c", g->delete_action); break;
#undef G
#undef D
#undef I
    }
end:
    if (!vt_size(&self->images_by_internal_id) && self->render_data.count) self->render_data.count = 0;
}

// }}}

static int
cmp_positions(const void *a_, const void *b_) {
    const TrackedPosition *a = a_, *b = b_;
    if (a->row != b->row) return a->row < b->row ? -1 : 1;
    return a->column < b->column ? -1 : (a->column > b->column ? 1 : 0);
}

// The positions of the placements, to be followed when the lines of the screen
// are rewrapped and passed to grman_resize(). The caller frees ans->items.
// Returns false if out of memory.
bool
grman_positions_for_resize(const GraphicsManager *self, TrackedPositions *ans) {
    *ans = (TrackedPositions){0};
    size_t capacity = 0;
    iter_images((GraphicsManager *)self) capacity += vt_size(&i.data->val->refs_by_internal_id);
    if (!capacity) return true;
    ans->items = malloc(capacity * sizeof(ans->items[0]));
    if (!ans->items) return false;
    iter_images((GraphicsManager *)self) {
        Image *img = i.data->val;
        iter_refs(img) {
            ImageRef *ref = i.data->val;
            if (ref->is_virtual_ref || is_cell_image(ref)) continue;
            ans->items[ans->count++] = (TrackedPosition){.row = ref->start_row, .column = (int64_t)ref->start_column + ref->moved_left_by, .owner = ref};
        }
    }
    if (ans->count > 1) qsort(ans->items, ans->count, sizeof(ans->items[0]), cmp_positions);
    return true;
}

static bool
gone_from_history_filter_func(ImageRef *ref, Image UNUSED *img, const void *data, CellPixelSize cell UNUSED) {
    // Relative placements live as long as their parents
    if (ref->is_virtual_ref || ref->parent.img) return false;
    return (int64_t)ref->start_row + ref->effective_num_rows <= -(int64_t)*(const index_type *)data;
}

// Move the placements to positions, which are those from grman_positions_for_resize() after the lines were rewrapped
void
grman_resize(GraphicsManager *self, const TrackedPositions *positions, index_type old_columns, index_type num_history_lines, CellPixelSize cell) {
    set_layers_dirty(self);
    if (!positions->count) return;
    for (size_t i = 0; i < positions->count; i++) {
        const TrackedPosition *p = positions->items + i;
        ImageRef *ref = p->owner;
        ref->keep_in_view = !ref->parent.img && (ref->moved_left_by || (int64_t)ref->start_column + ref->effective_num_cols <= old_columns);
        ref->start_row = (int32_t)MAX(INT32_MIN, MIN(p->row, INT32_MAX));
        ref->start_column = (int32_t)MAX(INT32_MIN, MIN(p->column, INT32_MAX));
    }
    modify_refs(self, &num_history_lines, gone_from_history_filter_func, cell);
}

// Images that were not cut off at the right edge of the screen before a resize, but now are, such as those that are
// centered or right aligned, are moved left until they fit, if there is no text next to them. They move back when the
// screen is wide enough again. Those already moved are kept in view even if there is now text next to them.
void
grman_keep_images_in_view(GraphicsManager *self, index_type columns, rows_are_blank_func rows_are_blank, void *data) {
    iter_images(self) {
        Image *img = i.data->val;
        iter_refs(img) {
            ImageRef *ref = i.data->val;
            if (!ref->keep_in_view) continue;
            ref->keep_in_view = false;
            const bool was_moved = ref->moved_left_by != 0;
            ref->moved_left_by = 0;
            const int64_t excess = (int64_t)ref->start_column + ref->effective_num_cols - columns;
            if (excess <= 0 || ref->start_column <= 0) continue;
            if (!was_moved && !rows_are_blank(data, ref->start_row, ref->effective_num_rows)) continue;
            ref->moved_left_by = (int32_t)MIN(excess, ref->start_column);
            ref->start_column -= ref->moved_left_by;
        }
    }
}

void
grman_rescale(GraphicsManager *self, CellPixelSize cell) {
    ImageRef *ref;
    Image *img;
    set_layers_dirty(self);
    iter_images(self) {
        img = i.data->val;
        iter_refs(img) {
            ref = i.data->val;
            if (ref->is_virtual_ref || is_cell_image(ref)) continue;
            // Computed from the size of the cell the image was placed with, so that errors do not accumulate
            const CellPixelSize pc = ref->placed.cell;
            ref->cell_x_offset = MIN((uint32_t)((uint64_t)ref->placed.x_offset * cell.width / pc.width), cell.width - 1);
            ref->cell_y_offset = MIN((uint32_t)((uint64_t)ref->placed.y_offset * cell.height / pc.height), cell.height - 1);
            ref->scale = MIN((float)cell.width / pc.width, (float)cell.height / pc.height);
            update_dest_rect(ref, ref->num_cols, ref->num_rows, cell);
        }
    }
}

// Reading image data {{{

// The raw data in each chunk of the reply to a read command, as in the chunks
// clients transmit data in, whose base64 encoding is 4096 bytes
#define READ_CHUNK_SIZE 3072u
// The most data sent in the reply to a read command, its base64 encoding has
// to fit in the buffer of the data written to the child
#define MAX_READ_DATA_SIZE (64u * 1024u * 1024u)

// Allows a=r commands that have token as their payload to read the data of
// the images of self, refuses them all when sz is zero
void
grman_set_read_token(GraphicsManager *self, const uint8_t *token, size_t sz) {
    self->read_token_sz = MIN(sz, sizeof(self->read_token));
    memcpy(self->read_token, token, self->read_token_sz);
}

static bool
is_read_token(const GraphicsManager *self, const uint8_t *payload, size_t sz) {
    if (!self->read_token_sz || sz != self->read_token_sz) return false;
    uint8_t diff = 0; // compared in constant time, the token is a secret
    for (size_t i = 0; i < sz; i++) diff |= self->read_token[i] ^ payload[i];
    return diff == 0;
}

// The reply to an a=r command is the data of a frame of the image, in the
// same chunked escape codes clients transmit data with, which all have the id
// of the image. It is too large for the response of the command, so it is
// kept for the caller to write, see grman_read_reply(). Returns the response
// for errors.
static const char *
handle_read_command(GraphicsManager *self, const GraphicsCommand *g, const uint8_t *payload) {
    if (!g->id && !g->image_number) {
        REPORT_ERROR("Read graphics command without image id or number");
        return NULL;
    }
    if (!is_read_token(self, payload, g->payload_sz)) {
        set_command_failed_response("EPERM", "Reading image data needs the read token");
        return finish_command_response(g, false);
    }
    Image *img = g->id ? img_by_client_id(self, g->id) : img_by_client_number(self, g->image_number);
    if (!img) {
        set_command_failed_response("ENOENT", "Read command refers to non-existent image with id: %u and number: %u", g->id, g->image_number);
        return finish_command_response(g, false);
    }
    const uint32_t frame_number = g->frame_number ? g->frame_number : img->current_frame_index + 1;
    Frame *f = img->root_frame_data_loaded ? frame_for_number(img, frame_number) : NULL;
    if (!f) {
        set_command_failed_response("ENOENT", "No frame with number: %u found", frame_number);
        return finish_command_response(g, false);
    }
    CoalescedFrameData cfd = get_coalesced_frame_data(self, img, f);
    if (!cfd.buf) {
        if (PyErr_Occurred()) PyErr_Print();
        set_command_failed_response("ENODATA", "Failed to read the data of frame: %u", frame_number);
        return finish_command_response(g, false);
    }
    RAII_ALLOC(uint8_t, data, cfd.buf);
    const uint32_t fmt = img->indexed_px_sz ? img->indexed_px_sz * 8u : (cfd.is_opaque ? RGB : RGBA);
    const size_t sz = (size_t)img->width * img->height * (fmt / 8);
    if (sz > MAX_READ_DATA_SIZE) {
        set_command_failed_response("EFBIG", "The data of the frame is too large to send: %zu bytes", sz);
        return finish_command_response(g, false);
    }
    char ids[64];
    if (g->image_number) snprintf(ids, sizeof(ids), "i=%u,I=%u", img->client_id, g->image_number);
    else snprintf(ids, sizeof(ids), "i=%u", img->client_id);
    const size_t num_chunks = (sz + READ_CHUNK_SIZE - 1) / READ_CHUNK_SIZE;
    const size_t header_sz = 128, chunk_b64_sz = 4 * READ_CHUNK_SIZE / 3;
    char *buf = malloc(num_chunks * (header_sz + chunk_b64_sz));
    if (!buf) fatal("Out of memory");
    char *p = buf;
    for (size_t i = 0, offset = 0; i < num_chunks; i++, offset += READ_CHUNK_SIZE) {
        const size_t chunk = MIN(READ_CHUNK_SIZE, sz - offset);
        if (i) p += snprintf(p, header_sz, "\x1b_G%s,m=%d;", ids, i + 1 < num_chunks);
        else p += snprintf(p, header_sz, "\x1b_G%s,r=%u,f=%u,s=%u,v=%u,m=%d;", ids, frame_number, fmt, img->width, img->height, num_chunks > 1);
        size_t b64_sz = chunk_b64_sz;
        base64_encode8(data + offset, chunk, (unsigned char *)p, &b64_sz, true);
        p += b64_sz;
        *p++ = 0x1b;
        *p++ = '\\';
    }
    free(self->read_reply.buf);
    self->read_reply.buf = buf;
    self->read_reply.sz = p - buf;
    return NULL;
}

// The escape codes of the reply to the last command, when it read image data,
// to be written to the child as they are, NULL otherwise
const char *
grman_read_reply(const GraphicsManager *self, size_t *sz) {
    *sz = self->read_reply.sz;
    return self->read_reply.buf;
}

// Frees the reply to the last read command once the caller tried to write it,
// returning the response to write in its place when it was not written. The
// client waits for the reply, so it is told when the reply did not fit in the
// buffer of the data written to the child.
const char *
grman_finish_read_reply(GraphicsManager *self, const GraphicsCommand *g, bool written) {
    free(self->read_reply.buf);
    self->read_reply.buf = NULL;
    self->read_reply.sz = 0;
    if (written) return NULL;
    set_command_failed_response("EFBIG", "The data of the frame is too large to send now");
    return finish_command_response(g, false);
}

// }}}

// Unverified transmission media, see harden_graphics_protocol {{{

// Programs find out what works by transmitting a small sample, not necessarily
// using a query, which cannot be told apart from an actual image. But samples
// are not displayed, so what is reported to the user is displaying an image
// that was transmitted with an unverified medium, or trying to, when such media
// are blocked. In that case there is no image, so remember its id.

// Returns the medium of the image, zero if it was not refused
static unsigned char
forget_refused_image(GraphicsManager *self, uint32_t client_id, uint32_t client_number) {
#define u self->unverified
    for (unsigned i = u.num_images; i-- > 0;) {
        const RefusedImage r = u.images[i];
        if ((client_id && r.client_id == client_id) || (client_number && r.client_number == client_number)) {
            remove_i_from_array(u.images, i, u.num_images);
            return r.medium;
        }
    }
    return 0;
}

static void
remember_refused_image(GraphicsManager *self, uint32_t client_id, uint32_t client_number, unsigned char medium) {
    if (!client_id && !client_number) return; // cannot be displayed
    forget_refused_image(self, client_id, client_number);
    if (u.num_images >= arraysz(u.images)) remove_i_from_array(u.images, 0, u.num_images);
    u.images[u.num_images++] = (RefusedImage){.client_id = client_id, .client_number = client_number, .medium = medium};
#undef u
}

// Whether loading with an unverified medium succeeds tells the program that a
// file exists and how large it is at least, for files it cannot read itself.
// Programs that display images rarely fail to load them, while one searching
// for files fails most of the time. So only UNVERIFIED_FAILURE_BURST failures
// are allowed, of which one is forgotten every UNVERIFIED_FAILURE_INTERVAL.
// Once they are used up these media are blocked for both screens of the window,
// see load_image_data(), until the user resets the terminal. Successes do not
// count, as a program can have as many as it likes with a file it knows of.
#define UNVERIFIED_FAILURE_BURST 10u
#define UNVERIFIED_FAILURE_INTERVAL s_to_monotonic_t(30ll)

static void
charge_unverified_medium(GraphicsManager *self) {
    UnverifiedMediaLimit *l = self->unverified.limit;
    if (l->blocked) return;
    const monotonic_t now = monotonic();
    const monotonic_t forgotten = l->used ? (now - l->refilled_at) / UNVERIFIED_FAILURE_INTERVAL : 0;
    if (forgotten >= (monotonic_t)l->used) {
        l->used = 0;
        l->refilled_at = now;
    } else if (forgotten > 0) {
        l->used -= (unsigned)forgotten;
        l->refilled_at += forgotten * UNVERIFIED_FAILURE_INTERVAL;
    }
    if (++l->used >= UNVERIFIED_FAILURE_BURST) l->blocked = true;
}

// Called after a command loaded data with an unverified medium, or failed to,
// before its response is finished. A transmission that is to be continued has
// not failed.
static void
unverified_medium_used(GraphicsManager *self, const unsigned char medium) {
    if (!medium) return;
    if (command_response[0]) {
        // one that was refused because of harden_graphics_protocol says nothing about the file
        if (!self->unverified.refused) charge_unverified_medium(self);
    } else if (medium == 'f' && self->unverified.partial_read) {
        // The file is larger or smaller than what was asked for, which is how
        // a program finds out the size of a file: every size up to the actual
        // one succeeds. Programs that display images read all of the file. Not for
        // shared memory, whose size can be rounded up, nor temporary files,
        // which are removed.
        charge_unverified_medium(self);
    }
}

// Use the limit of other, which the two screens of a window share
void
grman_share_unverified_media_limit(GraphicsManager *self, GraphicsManager *other) {
    Py_XSETREF(self->unverified.limit_owner, Py_NewRef((PyObject *)other));
    self->unverified.limit = other->unverified.limit;
}

bool
grman_unverified_media_blocked(const GraphicsManager *self) {
    return self->unverified.limit->blocked;
}

// Unblocking is only for the user, it also forgets the failures so far
void
grman_block_unverified_media(GraphicsManager *self, bool blocked) {
    *self->unverified.limit = (UnverifiedMediaLimit){.blocked = blocked};
}

// The unverified medium of the image that the last command displayed, or tried
// to and was refused, zero if there is none
unsigned char
grman_displayed_unverified_medium(const GraphicsManager *self) {
    return self->unverified.displayed;
}
// }}}

// A query that arrives between the chunks of a transmission. It is loaded
// separately, so that it is not taken for the next chunk and does not disturb
// what has been loaded so far.
static const char *
handle_query_during_load(GraphicsManager *self, const GraphicsCommand *g, const uint8_t *payload, bool *is_dirty, uint32_t q_iid) {
    const GraphicsCommand response = {.id = q_iid, .quiet = g->quiet};
    if (g->more) {
        // its chunks could not be told apart from those of the transmission
        set_command_failed_response("EINVAL", "Cannot send a chunked query during another chunked transmission");
        return finish_command_response(&response, false);
    }
    const LoadData load = self->currently_loading;
    self->currently_loading = (const LoadData){0};
    // the image being loaded has no data yet, it must not be removed
    const id_type loading_image = load.loading_for.image_id;
    Image *image = handle_add_command(self, g, payload, is_dirty, 0, true, loading_image);
    unverified_medium_used(self, unverified_medium(g));
    const char *ret = finish_command_response(&response, image != NULL);
    free_load_data(&self->currently_loading);
    self->currently_loading = load;
    remove_images(self, add_trim_predicate, loading_image);
    return ret;
}

const char *
grman_handle_command(GraphicsManager *self, const GraphicsCommand *g, const uint8_t *payload, Cursor *c, bool *is_dirty, CellPixelSize cell) {
    const char *ret = NULL;
    command_response[0] = 0;
    self->context_made_current_for_this_command = false;
    self->unverified.refused = 0;
    self->unverified.displayed = 0;
    self->unverified.partial_read = false;

    if (g->handle_verb == 'F') {
        // More of the data of a file, which must not become part of anything
        // else, for example, when the command that started it failed
        const GraphicsCommand *start = &self->currently_loading.start_command;
        if (!self->currently_loading.loading_for.image_id || start->handle_verb != 'f' || start->image_handle != g->image_handle) return NULL;
    }

    if (g->id && g->image_number) {
        set_command_failed_response("EINVAL", "Must not specify both image id and image number");
        return finish_command_response(g, false);
    }

    unsigned char action = g->action;
    if (!action && self->currently_loading.loading_for.image_id && self->currently_loading.start_command.action == 'f') {
        // A continuation chunk carries no action key, so when the chunked
        // load was started by an a=f command, route it to the frame load
        // handler rather than the add handler
        action = 'f';
    }
    switch (action) {
        case 0:
        case 't':
        case 'T':
        case 'q': {
            uint32_t iid = g->id, q_iid = iid, quiet = g->quiet;
            // the later chunks of a query have neither its action nor its id
            const bool is_query_chunk = !g->action && self->currently_loading.loading_for.image_id && self->currently_loading.start_command.action == 'q';
            if (is_query_chunk) {
                q_iid = self->currently_loading.query_id;
                if (!quiet) quiet = self->currently_loading.start_command.quiet;
            }
            const bool is_query = g->action == 'q' || is_query_chunk;
            if (is_query) {
                iid = 0;
                if (!q_iid) {
                    REPORT_ERROR("Query graphics command without image id");
                    break;
                }
            }
            if (is_query && g->report_supported) {
                // A feature query transmits no image data, so it must not
                // interfere with any chunked load that is in progress
                ret = finish_command_response_with_keys(&(const GraphicsCommand){.id = q_iid, .quiet = g->quiet}, true, supported_keys_for_query(g));
                break;
            }
            if (is_query && self->currently_loading.loading_for.image_id && self->currently_loading.start_command.action != 'q') {
                ret = handle_query_during_load(self, g, payload, is_dirty, q_iid);
                break;
            }
            // only the first chunk of a transmission has the medium
            const bool continues_load =
                (!g->transmission_type || g->transmission_type == 'd') && g->handle_verb != 'f' && self->currently_loading.loading_for.image_id;
            const unsigned char load_medium = unverified_medium(continues_load ? &self->currently_loading.start_command : g);
            Image *image = handle_add_command(self, g, payload, is_dirty, iid, is_query, 0);
            unverified_medium_used(self, load_medium);
            if (!self->currently_loading.loading_for.image_id) free_load_data(&self->currently_loading);
            // the image of a query is needed until all its chunks arrive
            const bool is_loading = self->currently_loading.loading_for.image_id != 0;
            if (is_loading) self->currently_loading.query_id = is_query ? q_iid : 0;
            GraphicsCommand *lg = &self->currently_loading.start_command;
            if (g->quiet) lg->quiet = g->quiet;
            if (is_query) ret = finish_command_response(&(const GraphicsCommand){.id = q_iid, .quiet = quiet}, image != NULL);
            else {
                ret = finish_command_response(lg, image != NULL);
                if (self->unverified.refused) {
                    if (lg->action == 'T') self->unverified.displayed = self->unverified.refused;
                    // with a number the id is one chosen by us, that is still free
                    else remember_refused_image(self, lg->image_number ? 0 : lg->id, lg->image_number, self->unverified.refused);
                } else if (image && image->root_frame_data_loaded) forget_refused_image(self, lg->id, lg->image_number);
            }
            if (lg->action == 'T' && image && image->root_frame_data_loaded) handle_put_command(self, lg, c, is_dirty, image, cell);
            id_type added_image_id = image ? image->internal_id : 0;
            if (is_query && !is_loading) remove_images(self, add_trim_predicate, 0);
            if (self->used_storage > self->storage_limit) apply_storage_quota(self, self->storage_limit, added_image_id);
            break;
        }
        case 'a':
        case 'f': {
            if (!g->id && !g->image_number && !self->currently_loading.loading_for.image_id) {
                REPORT_ERROR("Add frame data command without image id or number");
                break;
            }
            Image *img;
            // only the chunks that continue a transmission need not name the image
            if (!g->id && !g->image_number) img = img_by_internal_id(self, self->currently_loading.loading_for.image_id);
            else img = g->id ? img_by_client_id(self, g->id) : img_by_client_number(self, g->image_number);
            if (!img) {
                set_command_failed_response("ENOENT", "Animation command refers to non-existent image with id: %u and number: %u", g->id, g->image_number);
                ret = finish_command_response(g, false);
            } else {
                GraphicsCommand ag = *g;
                if (action == 'f') {
                    ag.action = action;
                    if (!ag.id && !ag.image_number) {
                        // continuation chunk, which carries either no action
                        // key or a=f, the response must identify the image
                        // from the start command
                        ag.id = self->currently_loading.start_command.id;
                        ag.image_number = self->currently_loading.start_command.image_number;
                    }
                    // only the first chunk of a transmission has the medium
                    const bool is_next_chunk = (!ag.transmission_type || ag.transmission_type == 'd') && ag.handle_verb != 'f' &&
                                               self->currently_loading.loading_for.image_id == img->internal_id;
                    const unsigned char medium = unverified_medium(is_next_chunk ? &self->currently_loading.start_command : &ag);
                    Image *const animated_image = img;
                    img = handle_animation_frame_load_command(self, &ag, img, payload, is_dirty);
                    unverified_medium_used(self, medium);
                    if (medium && (img || self->unverified.refused)) {
                        if (vt_size(&animated_image->refs_by_internal_id)) self->unverified.displayed = medium;
                        else animated_image->unverified_medium = medium;
                    }
                    if (!self->currently_loading.loading_for.image_id) free_load_data(&self->currently_loading);
                    if (!ag.frame_number) ag.frame_number = self->currently_loading.start_command.frame_number;
                    if (g->quiet) ag.quiet = g->quiet;
                    else ag.quiet = self->currently_loading.start_command.quiet;
                    ret = finish_command_response(&ag, img != NULL);
                } else if (ag.action == 'a') {
                    handle_animation_control_command(self, is_dirty, &ag, img);
                }
            }
            break;
        }
        case 'p': {
            if (!g->id && !g->image_number) {
                REPORT_ERROR("Put graphics command without image id or number");
                break;
            }
            const unsigned char refused = forget_refused_image(self, g->id, g->image_number);
            uint32_t image_id = handle_put_command(self, g, c, is_dirty, NULL, cell);
            if (refused) self->unverified.displayed = refused;
            GraphicsCommand rg = *g;
            rg.id = image_id;
            ret = finish_command_response(&rg, true);
            break;
        }
        case 'd': handle_delete_command(self, g, c, is_dirty, cell); break;
        case 'c':
            if (!g->id && !g->image_number) {
                REPORT_ERROR("Compose frame data command without image id or number");
                break;
            }
            Image *img = g->id ? img_by_client_id(self, g->id) : img_by_client_number(self, g->image_number);
            if (!img) {
                set_command_failed_response("ENOENT", "Animation command refers to non-existent image with id: %u and number: %u", g->id, g->image_number);
                ret = finish_command_response(g, false);
            } else {
                handle_compose_command(self, is_dirty, g, img);
                ret = finish_command_response(g, true);
            }
            break;
        case 'r': ret = handle_read_command(self, g, payload); break;
        default: REPORT_ERROR("Unknown graphics command action: %c", g->action); break;
    }
    return ret;
}


static Image *
img_by_handle(const GraphicsManager *self, uint64_t handle) {
    if (!handle) return NULL;
    iter_images((GraphicsManager *)self) {
        Image *img = i.data->val;
        if (img->handle == handle) return img;
    }
    return NULL;
}

bool
grman_has_handle(const GraphicsManager *self, uint64_t handle) {
    return img_by_handle(self, handle) != NULL;
}

// Replace the data of the frame r, and where it is drawn, as if it had been
// added with these keys. Unlike an edit, the frame can stay drawn over another
// one, and nothing is composed. There is no need for the other frames to have
// their data yet.
static void
handle_replace_frame_command(GraphicsManager *self, const GraphicsCommand *g, Image *img, const uint8_t *payload, bool *is_dirty) {
    uint32_t fmt = g->format ? g->format : RGBA;
    unsigned char tt = 'd';
    const bool is_chunked_continuation = self->currently_loading.loading_for.image_id == img->internal_id;
    if (is_chunked_continuation) { INIT_CHUNKED_LOAD; }
    if (img->indexed_px_sz || fmt == INDEXED || fmt == INDEXED_ALPHA) return;
    if (!is_chunked_continuation) {
        self->currently_loading.loading_for = (const ImageAndFrame){0};
        if (g->data_width > MAX_IMAGE_DIMENSION || g->data_height > MAX_IMAGE_DIMENSION || !frame_for_number(img, g->frame_number)) return;
        if (!initialize_load_data(self, g, img, tt, fmt, g->frame_number - 1)) return;
    }
    LoadData *load_data = &self->currently_loading;
    img = load_image_data(self, img, g, tt, fmt, payload);
    if (!img || !load_data->loading_completed_successfully) return;
    load_data->loading_for = (const ImageAndFrame){0};
    img = process_image_data(self, img, g, fmt);
    if (!img || !load_data->loading_completed_successfully) return;
    const size_t bytes_per_pixel = load_data->is_opaque ? 3 : 4;
    if (load_data->data_sz < bytes_per_pixel * load_data->width * load_data->height) return;
    if (load_data->width > img->width || load_data->height > img->height) return;
    Frame *frame = frame_for_number(img, g->frame_number), *base = NULL;
    if (!frame) return;
    if (g->other_frame_number && (!(base = frame_for_number(img, g->other_frame_number)) || base == frame)) return;
    // the first frame is the whole image
    if (frame == &img->root_frame && (base || load_data->width != img->width || load_data->height != img->height)) return;
    frame->width = load_data->width;
    frame->height = load_data->height;
    frame->x = g->x_offset;
    frame->y = g->y_offset;
    frame->is_4byte_aligned = load_data->is_4byte_aligned;
    frame->is_opaque = load_data->is_opaque;
    frame->alpha_blend = g->blend_mode != 1 && !load_data->is_opaque;
    frame->bgcolor = g->bgcolor;
    frame->base_frame_id = base ? base->id : 0;
    if (!add_load_data_to_cache(self, img, frame->id, frame->transient)) {
        if (PyErr_Occurred()) PyErr_Print();
        return;
    }
    // show it, if the current frame is drawn with it
    const Frame *f = current_frame(img);
    for (unsigned depth = 0; f && depth <= 32; depth++) {
        if (f->id == frame->id) {
            update_current_frame(self, img, NULL);
            *is_dirty = true;
            break;
        }
        f = f->base_frame_id ? frame_for_id(img, f->base_frame_id) : NULL;
    }
}

// Private commands, which the daemon of a domain uses to restore the images of a
// screen, see tools/vt/screen_state.go. They refer to images by random handles,
// which programs cannot guess, have no replies and only direct transmission.
// The exceptions are the verbs f and F, see screen_handle_graphics_command(),
// with which the daemon sends the data of files that programs refer to. These are
// commands of the program, with replies, whose errors must not tell it about the
// contents of the file. f is the first chunk and F the next ones, which are
// ignored unless the transmission they continue is that of the f with the same,
// random, handle. The t key of f is the medium the program used, for
// harden_graphics_protocol.
// The other verbs are:
//   n: give the image with the id i the handle
//   u: as n, and remove the id and number of the image, the handle can be zero
//   s: replace the data of a frame of the image, see handle_replace_frame_command()
//   r: run the a=f or a=a command on the image with the handle
//   c: as r for a=f, but as a transmission of the program, which its next
//      chunks, sent without the handle, finish
//   d: forget the handle
//   b: as a=t, without data, for an image that is transparent, or black with
//      f=24, until its data is sent. The handle is zero.
void
grman_handle_private_command(GraphicsManager *self, const GraphicsCommand *g, const uint8_t *payload, bool *is_dirty) {
    command_response[0] = 0;
    self->context_made_current_for_this_command = false;
    if (g->handle_verb == 'n' || g->handle_verb == 'u') {
        Image *img = g->id ? img_by_client_id(self, g->id) : NULL;
        if (!img) return;
        img->handle = g->image_handle;
        if (g->handle_verb == 'u') remove_image_id(self, is_dirty, img);
        return;
    }
    if (g->handle_verb == 'b') {
        if ((g->action && g->action != 't') || (g->transmission_type && g->transmission_type != 'd') || (g->format != RGB && g->format != RGBA) ||
            g->compressed || g->more || !g->data_width || !g->data_height)
            return;
        // apart from the transmissions of programs and of other private commands
        const LoadData saved = self->currently_loading;
        self->currently_loading = (const LoadData){0};
        Image *blank = handle_add_command(self, g, payload, is_dirty, g->id, false, saved.loading_for.image_id);
        const id_type blank_id = blank ? blank->internal_id : 0;
        free_load_data(&self->currently_loading);
        self->currently_loading = saved;
        if (self->used_storage > self->storage_limit) apply_storage_quota(self, self->storage_limit, blank_id);
        return;
    }
    Image *img = img_by_handle(self, g->image_handle);
    if (!img) return;
    if (g->handle_verb == 'd') {
        img->handle = 0;
        return;
    }
    if (g->handle_verb == 's') {
        if (g->transmission_type && g->transmission_type != 'd') return;
        SWAP(self->currently_loading, self->private_loading);
        handle_replace_frame_command(self, g, img, payload, is_dirty);
        if (!self->currently_loading.loading_for.image_id) free_load_data(&self->currently_loading);
        SWAP(self->currently_loading, self->private_loading);
        return;
    }
    if (g->handle_verb != 'r' && g->handle_verb != 'c') return;
    if (g->action == 'a') {
        handle_animation_control_command(self, is_dirty, g, img);
        return;
    }
    if (g->action != 'f' || (g->transmission_type && g->transmission_type != 'd')) return;
    const bool is_private = g->handle_verb == 'r';
    if (is_private) SWAP(self->currently_loading, self->private_loading);
    GraphicsCommand ag = *g;
    ag.handle_verb = 0;
    ag.image_handle = 0;
    handle_animation_frame_load_command(self, &ag, img, payload, is_dirty);
    if (!self->currently_loading.loading_for.image_id) free_load_data(&self->currently_loading);
    if (is_private) SWAP(self->currently_loading, self->private_loading);
}

// Boilerplate {{{
static PyObject *
new_graphicsmanager_object(PyTypeObject UNUSED *type, PyObject UNUSED *args, PyObject UNUSED *kwds) {
    PyObject *ans = (PyObject *)grman_alloc(false);
    if (ans == NULL) PyErr_NoMemory();
    return ans;
}

static PyObject *
image_as_dict(GraphicsManager *self, Image *img) {
#define U(x) #x, (unsigned int)(img->x)
#define B(x) #x, img->x ? Py_True : Py_False
    PyObject *frames = PyTuple_New(img->extra_framecnt);
    for (unsigned i = 0; i < img->extra_framecnt; i++) {
        Frame *f = img->extra_frames + i;
        CoalescedFrameData cfd = get_coalesced_frame_data(self, img, f);
        if (!cfd.buf) {
            PyErr_SetString(PyExc_RuntimeError, "Failed to get data for frame");
            return NULL;
        }
        PyTuple_SET_ITEM(
            frames,
            i,
            Py_BuildValue("{sI sI sy#}", "gap", f->gap, "id", f->id, "data", cfd.buf, (Py_ssize_t)((cfd.is_opaque ? 3 : 4) * img->width * img->height)));
        free(cfd.buf);
        if (PyErr_Occurred()) {
            Py_CLEAR(frames);
            return NULL;
        }
    }
    CoalescedFrameData cfd = get_coalesced_frame_data(self, img, &img->root_frame);
    if (!cfd.buf) {
        PyErr_SetString(PyExc_RuntimeError, "Failed to get data for root frame");
        return NULL;
    }
    PyObject *ans = Py_BuildValue(
        "{sK sI sI sI sI sI sI "
        "sO sI sO "
        "sI sI sI "
        "sI sI sy# sN sI}",
        "texture_id",
        (unsigned long long)texture_id_for_img(img),
        U(client_id),
        U(width),
        U(height),
        U(internal_id),
        "refs.count",
        (unsigned int)vt_size(&img->refs_by_internal_id),
        U(client_number),

        B(root_frame_data_loaded),
        U(animation_state),
        "is_4byte_aligned",
        img->root_frame.is_4byte_aligned ? Py_True : Py_False,

        U(current_frame_index),
        "root_frame_gap",
        img->root_frame.gap,
        U(current_frame_index),

        U(animation_duration),
        U(displayed_frame_id),
        "data",
        cfd.buf,
        (Py_ssize_t)((img->indexed_px_sz ? img->indexed_px_sz : (cfd.is_opaque ? 3 : 4)) * img->width * img->height),
        "extra_frames",
        frames,
        U(indexed_px_sz));
    free(cfd.buf);
    if (ans) {
        PyObject *root_frame_id = PyLong_FromUnsignedLong(img->root_frame.id);
        if (!root_frame_id || PyDict_SetItemString(ans, "root_frame_id", root_frame_id) != 0) Py_CLEAR(ans);
        Py_XDECREF(root_frame_id);
    }
    return ans;
#undef B
#undef U
}

#define W(x) static PyObject *py##x(GraphicsManager UNUSED *self, PyObject *args)
#define PA(fmt, ...) \
    if (!PyArg_ParseTuple(args, fmt, __VA_ARGS__)) return NULL;

// For tests: whether images_by_client_id has exactly the images that have a client id
W(client_id_index_is_valid) {
    (void)args;
    size_t num = 0;
    iter_images(self) {
        const Image *img = i.data->val;
        if (!img->client_id) continue;
        num++;
        if (img_by_client_id(self, img->client_id) != img) Py_RETURN_FALSE;
    }
    if (num != vt_size(&self->images_by_client_id)) Py_RETURN_FALSE;
    Py_RETURN_TRUE;
}

W(image_for_client_id) {
    unsigned long id = PyLong_AsUnsignedLong(args);
    Image *img = id ? img_by_client_id(self, id) : NULL;
    if (!img) { Py_RETURN_NONE; }
    return image_as_dict(self, img);
}

W(image_for_client_number) {
    unsigned long num = PyLong_AsUnsignedLong(args);
    Image *img = num ? img_by_client_number(self, num) : NULL;
    if (!img) Py_RETURN_NONE;
    return image_as_dict(self, img);
}

W(shm_write) {
    const char *name, *data;
    Py_ssize_t sz;
    PA("ss#", &name, &data, &sz);
    int fd = shm_open(name, O_CREAT | O_RDWR, S_IRUSR | S_IWUSR);
    if (fd == -1) {
        PyErr_SetFromErrnoWithFilename(PyExc_OSError, name);
        return NULL;
    }
    int ret = ftruncate(fd, sz);
    if (ret != 0) {
        safe_close(fd, __FILE__, __LINE__);
        PyErr_SetFromErrnoWithFilename(PyExc_OSError, name);
        return NULL;
    }
    void *addr = mmap(0, sz, PROT_WRITE, MAP_SHARED, fd, 0);
    if (addr == MAP_FAILED) {
        safe_close(fd, __FILE__, __LINE__);
        PyErr_SetFromErrnoWithFilename(PyExc_OSError, name);
        return NULL;
    }
    memcpy(addr, data, sz);
    if (munmap(addr, sz) != 0) {
        safe_close(fd, __FILE__, __LINE__);
        PyErr_SetFromErrnoWithFilename(PyExc_OSError, name);
        return NULL;
    }
    safe_close(fd, __FILE__, __LINE__);
    Py_RETURN_NONE;
}

W(shm_unlink) {
    char *name;
    PA("s", &name);
    int ret = shm_unlink(name);
    if (ret == -1) {
        PyErr_SetFromErrnoWithFilename(PyExc_OSError, name);
        return NULL;
    }
    Py_RETURN_NONE;
}

PyObject *
grman_render_data_as_python(GraphicsManager *self) {
    PyObject *ans = PyTuple_New(self->render_data.count);
    for (size_t i = 0; i < self->render_data.count; i++) {
        ImageRenderData *r = self->render_data.item + i;
#define R(which) Py_BuildValue("{sf sf sf sf}", "left", r->which.left, "top", r->which.top, "right", r->which.right, "bottom", r->which.bottom)
        PyTuple_SET_ITEM(
            ans,
            i,
            Py_BuildValue(
                "{sN sN sN sI sI si sK sK sI sO sI}",
                "src_rect",
                R(src_rect),
                "dest_rect",
                R(dest_rect),
                "sample_rect",
                R(sample_rect),
                "sampling_mode",
                (unsigned int)r->sampling_mode,
                "group_count",
                r->group_count,
                "z_index",
                r->z_index,
                "image_id",
                r->image_id,
                "ref_id",
                r->ref_id,
                "indexed_px_sz",
                (unsigned int)r->indexed_px_sz,
                "is_unscaled",
                r->is_unscaled ? Py_True : Py_False,
                "smooth_scroll_region",
                (unsigned int)r->smooth_scroll_region));
#undef R
    }
    return ans;
}

W(update_layers) {
    unsigned int scrolled_by, sx, sy;
    float xstart, ystart, dx, dy, scroll_offset_lines = 0.0f;
    CellPixelSize cell;
    PA("IffffIIII|f", &scrolled_by, &xstart, &ystart, &dx, &dy, &sx, &sy, &cell.width, &cell.height, &scroll_offset_lines);
    grman_update_layers(self, scrolled_by, scroll_offset_lines, xstart, ystart, dx, dy, sx, sy, cell, NULL, 0);
    return grman_render_data_as_python(self);
}

#define M(x, va) {#x, (PyCFunction)py##x, va, ""}

static PyMethodDef methods[] = {
    M(client_id_index_is_valid, METH_NOARGS),
    M(image_for_client_id, METH_O),
    M(image_for_client_number, METH_O),
    M(update_layers, METH_VARARGS),
    {NULL} /* Sentinel */
};

static PyObject *
get_image_count(GraphicsManager *self, void *closure UNUSED) {
    return PyLong_FromSize_t(vt_size(&self->images_by_internal_id));
}

static PyGetSetDef getsets[] = {
    {"image_count", (getter)get_image_count, NULL, NULL, NULL},
    {NULL},
};

static PyMemberDef members[] = {
    {"storage_limit", T_PYSSIZET, offsetof(GraphicsManager, storage_limit), 0, "storage_limit"},
    {"disk_cache", T_OBJECT_EX, offsetof(GraphicsManager, disk_cache), READONLY, "disk_cache"},
    {NULL},
};

PyTypeObject GraphicsManager_Type = {
    PyVarObject_HEAD_INIT(NULL, 0).tp_name = "fast_data_types.GraphicsManager",
    .tp_basicsize = sizeof(GraphicsManager),
    .tp_dealloc = (destructor)dealloc,
    .tp_flags = Py_TPFLAGS_DEFAULT,
    .tp_doc = "GraphicsManager",
    .tp_new = new_graphicsmanager_object,
    .tp_methods = methods,
    .tp_members = members,
    .tp_getset = getsets,
};

static PyObject *
pycreate_canvas(PyObject *self UNUSED, PyObject *args) {
    unsigned int bytes_per_pixel;
    unsigned int over_width, width, height, x, y;
    Py_ssize_t over_sz;
    const uint8_t *over_data;
    if (!PyArg_ParseTuple(args, "y#IIIIII", &over_data, &over_sz, &over_width, &x, &y, &width, &height, &bytes_per_pixel)) return NULL;
    if (bytes_per_pixel != 3 && bytes_per_pixel != 4) {
        PyErr_SetString(PyExc_ValueError, "bytes_per_pixel must be 3 or 4");
        return NULL;
    }
    if (!over_width) {
        PyErr_SetString(PyExc_ValueError, "over_width must be non-zero");
        return NULL;
    }
    size_t canvas_sz = (size_t)width * height * bytes_per_pixel;
    PyObject *ans = PyBytes_FromStringAndSize(NULL, canvas_sz);
    if (!ans) return NULL;

    uint8_t *canvas = (uint8_t *)PyBytes_AS_STRING(ans);
    memset(canvas, 0, canvas_sz);
    ComposeData cd = {
        .needs_blending = bytes_per_pixel == 4,
        .over_width = over_width,
        .over_height = (size_t)over_sz / ((size_t)bytes_per_pixel * over_width),
        .under_width = width,
        .under_height = height,
        .over_px_sz = bytes_per_pixel,
        .under_px_sz = bytes_per_pixel,
        .over_offset_x = x,
        .over_offset_y = y};
    compose(cd, canvas, canvas_sz, over_data, (size_t)over_sz);

    return ans;
}

static PyMethodDef module_methods[] = {
    M(shm_write, METH_VARARGS), M(shm_unlink, METH_VARARGS), M(create_canvas, METH_VARARGS), {NULL, NULL, 0, NULL} /* Sentinel */
};


bool
init_graphics(PyObject *module) {
    if (PyType_Ready(&GraphicsManager_Type) < 0) return false;
    if (PyModule_AddObject(module, "GraphicsManager", (PyObject *)&GraphicsManager_Type) != 0) return false;
    if (PyModule_AddFunctions(module, module_methods) != 0) return false;
    if (PyModule_AddIntMacro(module, IMAGE_PLACEHOLDER_CHAR) != 0) return false;
    Py_INCREF(&GraphicsManager_Type);
    return true;
}

void
grman_mark_layers_dirty(GraphicsManager *self) {
    set_layers_dirty(self);
}
void
grman_set_window_id(GraphicsManager *self, id_type id) {
    self->window_id = id;
}
bool
grman_has_images(GraphicsManager *self) {
    return self->num_of_below_refs + self->num_of_negative_refs + self->num_of_positive_refs > 0;
}
GraphicsRenderData
grman_render_data(GraphicsManager *self) {
    GraphicsRenderData ans = {
        .count = self->render_data.count,
        .capacity = self->render_data.capacity,
        .images = self->render_data.item,
        .num_of_below_refs = self->num_of_below_refs,
        .num_of_negative_refs = self->num_of_negative_refs,
        .num_of_positive_refs = self->num_of_positive_refs,
        .num_of_indexed_refs = self->num_of_indexed_refs,
        .num_of_smooth_scroll_refs = self->num_of_smooth_scroll_refs,
    };
    return ans;
}
// }}}
