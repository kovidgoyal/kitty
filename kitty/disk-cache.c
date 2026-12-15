/*
 * disk-cache.c
 * Copyright (C) 2020 Kovid Goyal <kovid at kovidgoyal.net>
 *
 * Distributed under terms of the GPL3 license.
 */

#define MAX_KEY_SIZE 16u

#ifdef __APPLE__
// needed for memset_s
#define __STDC_WANT_LIB_EXT1__ 1
#endif
#include "disk-cache.h"
#include "safe-wrappers.h"
#include "simd-string.h"
#include "loop-utils.h"
#include "fast-file-copy.h"
#include "threading.h"
#include "cross-platform-random.h"
#include <structmember.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <fcntl.h>
#include <time.h>

typedef struct CacheKey {
    void *hash_key;
    unsigned short hash_keylen;
    // Whether the key is that of a borrower of the entry, see disk_cache_alias()
    bool borrowed;
} CacheKey;

typedef struct {
    uint8_t *data;
    size_t data_sz;
    bool written_to_disk, uses_encryption, memory_only;
    off_t pos_in_cache_file;
    // Incremented every time the data for an entry is replaced. Used to detect
    // entries that were replaced/removed while their previous data was being
    // written to disk by the write thread, see retire_currently_writing().
    unsigned long long generation;
    uint8_t encryption_key[64];
    // An entry can be stored under more than one key, see disk_cache_alias().
    // num_keys is the number of keys of the map it is stored under, refcnt
    // that plus the references held by the write thread and defrag(), which
    // release the lock while they use it.
    unsigned num_keys, refcnt;
    // The number of the keys that are borrowed, see disk_cache_alias()
    unsigned num_borrowed_keys;
    bool in_defrag;
} CacheValue;

#define NAME cache_map
#define KEY_TY CacheKey
#define VAL_TY CacheValue *
static uint64_t key_hash(KEY_TY k);
#define HASH_FN key_hash
static bool
keys_are_equal(CacheKey a, CacheKey b) {
    return a.hash_keylen == b.hash_keylen && memcmp(a.hash_key, b.hash_key, a.hash_keylen) == 0;
}
#define CMPR_FN keys_are_equal
static void
secure_zero(void *p, size_t sz) {
#ifdef __APPLE__
    memset_s(p, sz, 0, sz);
#elif defined(__NetBSD__)
    explicit_memset(p, 0, sz);
#else
    explicit_bzero(p, sz);
#endif
}
static void
free_cache_value(CacheValue *cv) {
    if (cv->refcnt > 1) {
        cv->refcnt--;
        return;
    }
    secure_zero(cv->encryption_key, sizeof(cv->encryption_key));
    free(cv->data);
    cv->data = NULL;
    free(cv);
}
// The destructor of the values of the map, called when a key is removed
static void
remove_key_of_cache_value(CacheValue *cv) {
    cv->num_keys--;
    free_cache_value(cv);
}
static void
free_cache_key(CacheKey cv) {
    free(cv.hash_key);
    cv.hash_key = NULL;
}
#define KEY_DTOR_FN free_cache_key
#define VAL_DTOR_FN remove_key_of_cache_value
#include "kitty-verstable.h"
static uint64_t
key_hash(CacheKey k) {
    return vt_hash_bytes(k.hash_key, k.hash_keylen);
}
#define cache_map_for_loop(i) vt_create_for_loop(cache_map_itr, i, &self->map)

typedef struct Hole {
    off_t pos, size;
} Hole;

#define NAME hole_pos_map
#define KEY_TY off_t
#define VAL_TY off_t
#include "kitty-verstable.h"
#define hole_pos_map_for_loop(i) vt_create_for_loop(hole_pos_map_itr, i, &self->holes.pos_map)

typedef struct PosList {
    size_t count, capacity;
    off_t *positions;
} PosList;
#define NAME hole_size_map
#define KEY_TY off_t
#define VAL_TY PosList
static void
free_pos_list(PosList p) {
    free(p.positions);
}
#define VAL_DTOR_FN free_pos_list
#include "kitty-verstable.h"
#define hole_size_map_for_loop(i) vt_create_for_loop(hole_size_map_itr, i, &holes->size_map)

typedef struct Holes {
    hole_pos_map pos_map, end_pos_map;
    hole_size_map size_map;
    off_t largest_hole_size;
} Holes;

typedef struct {
    PyObject_HEAD char *cache_dir;
    int cache_file_fd;
    Py_ssize_t small_hole_threshold;
    unsigned int defrag_factor;
    pthread_mutex_t lock;
    pthread_t write_thread;
    bool thread_started, lock_inited, loop_data_inited, shutting_down, fully_initialized;
    LoopData loop_data;
    struct {
        CacheValue val; // val.data is always plaintext
        // The entry whose data is being written, a reference is held to it
        CacheValue *entry;
        uint8_t enc_key[64];
        bool encrypted;
    } currently_writing;
    cache_map map;
    Holes holes;
    // owned_size is the size of the entries stored under a key that is not
    // borrowed, total_size that of all of them, see disk_cache_alias()
    unsigned long long total_size, owned_size, generation_counter;
    off_t end_of_data_offset;
    bool needs_encryption;
    struct {
        // Testing only, see wait_while_writes_paused()
        bool requested, active;
    } pause_writes;
} DiskCache;

#define mutex(op) pthread_mutex_##op(&self->lock)

static PyObject *
new_diskcache_object(PyTypeObject *type, PyObject UNUSED *args, PyObject UNUSED *kwds) {
    DiskCache *self;
    self = (DiskCache *)type->tp_alloc(type, 0);
    if (self) {
        self->cache_file_fd = -1;
        self->small_hole_threshold = 512;
        self->defrag_factor = 2;
        self->needs_encryption = true;
    }
    return (PyObject *)self;
}

static int
open_cache_file_without_tmpfile(const char *cache_path) {
    int fd = -1;
    static const char template[] = "%s/disk-cache-XXXXXXXXXXXX";
    const size_t sz = strlen(cache_path) + sizeof(template) + 4;
    RAII_ALLOC(char, buf, calloc(1, sz));
    if (!buf) {
        errno = ENOMEM;
        return -1;
    }
    snprintf(buf, sz - 1, template, cache_path);
    fd = safe_mkstemp(buf);
    if (fd > -1) unlink(buf);
    return fd;
}

static int
open_cache_file(const char *cache_path, bool *opened_securely) {
    int fd = -1;
    *opened_securely = false;
#ifdef O_TMPFILE
    while (fd < 0) {
        fd = safe_open(cache_path, O_TMPFILE | O_CLOEXEC | O_EXCL | O_RDWR, S_IRUSR | S_IWUSR);
        if (fd > -1 || errno != EINTR) break;
    }
    if (fd == -1) fd = open_cache_file_without_tmpfile(cache_path);
    else *opened_securely = true;
#else
    fd = open_cache_file_without_tmpfile(cache_path);
#endif
    return fd;
}

// Write loop {{{

typedef struct {
    CacheValue *cv; // a reference is held to it
    off_t old_offset, new_offset;
    size_t data_sz;
    unsigned long long generation;
} DefragEntry;

static void wait_while_writes_paused(DiskCache *self);
static void add_hole(DiskCache *self, const off_t pos, const off_t size);

static void
cleanup_holes(Holes *holes) {
    vt_cleanup(&holes->size_map);
    vt_cleanup(&holes->pos_map);
    vt_cleanup(&holes->end_pos_map);
    holes->largest_hole_size = 0;
}

static void
defrag(DiskCache *self) {
    int new_cache_file = -1;
    RAII_ALLOC(DefragEntry, defrag_entries, NULL);
    RAII_FreeFastFileCopyBuffer(fcb);
    bool lock_released = false, ok = false;
    size_t num_entries_to_defrag = 0;
    off_t current_pos = 0;

    off_t size_on_disk = self->end_of_data_offset;
    if (size_on_disk <= 0) goto cleanup;
    size_t num_entries = vt_size(&self->map);
    if (!num_entries) goto cleanup;
    bool opened_securely;
    new_cache_file = open_cache_file(self->cache_dir, &opened_securely);
    if (new_cache_file < 0) {
        perror("Failed to open second file for defrag of disk cache");
        goto cleanup;
    }
    defrag_entries = calloc(num_entries, sizeof(DefragEntry));
    if (!defrag_entries) goto cleanup;
    size_t total_data_size = 0;
    cache_map_for_loop(i) {
        CacheValue *s = i.data->val;
        // An entry stored under more than one key is copied only once
        if (s->written_to_disk && s->pos_in_cache_file > -1 && s->data_sz && !s->in_defrag) {
            total_data_size += s->data_sz;
            DefragEntry *e = defrag_entries + num_entries_to_defrag++;
            e->old_offset = s->pos_in_cache_file;
            e->data_sz = s->data_sz;
            e->generation = s->generation;
            // the mutex is released while copying, the entry stays valid as
            // we hold a reference to it, even if it is removed from the map
            e->cv = s;
            s->refcnt++;
            s->in_defrag = true;
        }
    }
    if (ftruncate(new_cache_file, total_data_size) != 0) {
        perror("Failed to allocate space for new disk cache file during defrag");
        goto cleanup;
    }
    lseek(new_cache_file, 0, SEEK_SET);

    wait_while_writes_paused(self); // testing only
    mutex(unlock);
    lock_released = true;

    for (size_t i = 0; i < num_entries_to_defrag; i++) {
        DefragEntry *e = defrag_entries + i;
        if (!copy_between_files(self->cache_file_fd, new_cache_file, e->old_offset, e->data_sz, &fcb)) {
            perror("Failed to copy data to new disk cache file during defrag");
            goto cleanup;
        }
        e->new_offset = current_pos;
        current_pos += e->data_sz;
    }
    ok = true;

cleanup:
    if (lock_released) mutex(lock);
    if (ok) {
        cleanup_holes(&self->holes);
        safe_close(self->cache_file_fd, __FILE__, __LINE__);
        self->cache_file_fd = new_cache_file;
        new_cache_file = -1;
        for (size_t i = 0; i < num_entries_to_defrag; i++) {
            DefragEntry *e = defrag_entries + i;
            CacheValue *cv = e->cv;
            if (cv->num_keys && cv->generation == e->generation && cv->written_to_disk && cv->pos_in_cache_file == e->old_offset)
                cv->pos_in_cache_file = e->new_offset;
            else add_hole(self, e->new_offset, e->data_sz);
        }
        self->end_of_data_offset = current_pos;
        self->needs_encryption = !opened_securely;
    }
    for (size_t i = 0; i < num_entries_to_defrag; i++) {
        defrag_entries[i].cv->in_defrag = false;
        free_cache_value(defrag_entries[i].cv);
    }
    if (new_cache_file > -1) safe_close(new_cache_file, __FILE__, __LINE__);
}

static void
append_position(PosList *p, off_t pos) {
    ensure_space_for(p, positions, off_t, p->count + 1, capacity, 8, false);
    p->positions[p->count++] = pos;
}

static void
add_hole_to_maps(Holes *holes, Hole h) {
    if (vt_is_end(vt_insert(&holes->pos_map, h.pos, h.size))) fatal("Out of memory");
    if (vt_is_end(vt_insert(&holes->end_pos_map, h.pos + h.size, h.size))) fatal("Out of memory");
    hole_size_map_itr i = vt_get_or_insert(&holes->size_map, h.size, (PosList){0});
    if (vt_is_end(i)) fatal("Out of memory");
    append_position(&(i.data->val), h.pos);
    holes->largest_hole_size = MAX(h.size, holes->largest_hole_size);
}

static void
update_largest_hole_size(Holes *holes) {
    holes->largest_hole_size = 0;
    hole_size_map_for_loop(i) {
        if (i.data->key > holes->largest_hole_size) holes->largest_hole_size = i.data->key;
    }
}

static void
remove_hole_from_maps_itr(Holes *holes, Hole h, hole_size_map_itr i, size_t pos_in_sizes_array) {
    vt_erase(&holes->pos_map, h.pos);
    vt_erase(&holes->end_pos_map, h.pos + h.size);
    if (i.data->val.count <= 1) {
        vt_erase_itr(&holes->size_map, i);
        if (h.size > holes->largest_hole_size) update_largest_hole_size(holes);
    } else remove_i_from_array(i.data->val.positions, pos_in_sizes_array, i.data->val.count);
}

static void
remove_hole_from_maps(Holes *holes, Hole h) {
    hole_size_map_itr i = vt_get(&holes->size_map, h.size);
    for (size_t x = 0; x < i.data->val.count; x++) {
        if (i.data->val.positions[x] == h.pos) {
            remove_hole_from_maps_itr(holes, h, vt_get(&holes->size_map, h.size), x);
            return;
        }
    }
}

static bool
find_hole_to_use(DiskCache *self, const off_t required_sz) {
    if (self->holes.largest_hole_size < required_sz) return false;
    hole_size_map_itr i = vt_get(&self->holes.size_map, required_sz);
    if (vt_is_end(i)) {
        for (i = vt_first(&self->holes.size_map); !vt_is_end(i); i = vt_next(i)) {
            if (i.data->key >= required_sz) break;
        }
    }
    if (vt_is_end(i)) return false;
    Hole h = {.pos = i.data->val.positions[i.data->val.count - 1], .size = i.data->key};
    remove_hole_from_maps_itr(&self->holes, h, i, i.data->val.count - 1);
    self->currently_writing.val.pos_in_cache_file = h.pos;
    if (required_sz < h.size) {
        h.pos += required_sz;
        h.size -= required_sz;
        if (h.size > self->small_hole_threshold) add_hole_to_maps(&self->holes, h);
    }
    return true;
}

static inline bool
needs_defrag(DiskCache *self) {
    return self->total_size && self->end_of_data_offset > 0 && (size_t)self->end_of_data_offset > self->total_size * self->defrag_factor;
}

static void
add_hole(DiskCache *self, const off_t pos, const off_t size) {
    if (size <= self->small_hole_threshold) return;
    if (vt_size(&self->holes.pos_map)) {
        // See if we can find a neighboring hole to merge this hole into
        // First look for a hole after us
        off_t end_pos = pos + size;
        hole_pos_map_itr i = vt_get(&self->holes.pos_map, end_pos);
        Hole original_hole, new_hole;
        bool found = false;
        if (vt_is_end(i)) {
            // Now look for a hole before us
            i = vt_get(&self->holes.end_pos_map, pos);
            if (!vt_is_end(i)) {
                original_hole.pos = i.data->key - i.data->val;
                original_hole.size = i.data->val;
                new_hole.pos = original_hole.pos;
                new_hole.size = original_hole.size + size;
                found = true;
            }
        } else {
            original_hole.pos = i.data->key;
            original_hole.size = i.data->val;
            new_hole.pos = pos;
            new_hole.size = original_hole.size + size;
            found = true;
            // there could be a hole before us as well
            i = vt_get(&self->holes.end_pos_map, pos);
            if (!vt_is_end(i)) {
                self->holes.largest_hole_size = MAX(self->holes.largest_hole_size, new_hole.size);
                remove_hole_from_maps(&self->holes, original_hole);
                original_hole.pos = i.data->key - i.data->val;
                original_hole.size = i.data->val;
                new_hole.pos = original_hole.pos;
                new_hole.size += original_hole.size;
            }
        }
        if (found) {
            // prevent remove_hole_from_maps updating largest hole size
            self->holes.largest_hole_size = MAX(self->holes.largest_hole_size, new_hole.size);
            remove_hole_from_maps(&self->holes, original_hole);
            add_hole_to_maps(&self->holes, new_hole);
            return;
        }
    }
    Hole h = {.pos = pos, .size = size};
    add_hole_to_maps(&self->holes, h);
}

static void
remove_from_disk(DiskCache *self, CacheValue *s) {
    if (s->written_to_disk) {
        s->written_to_disk = false;
        if (s->data_sz && s->pos_in_cache_file > -1) add_hole(self, s->pos_in_cache_file, s->data_sz);
        s->pos_in_cache_file = -1;
    }
}

static void
clear_enc_key(DiskCache *self) {
    secure_zero(self->currently_writing.enc_key, sizeof(self->currently_writing.enc_key));
    self->currently_writing.encrypted = false;
}

static bool
find_cache_entry_to_write(DiskCache *self) {
    if (needs_defrag(self)) defrag(self);
    cache_map_for_loop(i) {
        CacheValue *s = i.data->val;
        if (!s->written_to_disk) {
            if (s->data) {
                clear_enc_key(self);
                if (self->currently_writing.val.data) free(self->currently_writing.val.data);
                self->currently_writing.val.data = s->data;
                s->data = NULL;
                self->currently_writing.val.data_sz = s->data_sz;
                self->currently_writing.val.generation = s->generation;
                self->currently_writing.val.pos_in_cache_file = -1;
                self->currently_writing.entry = s;
                s->refcnt++;
                find_hole_to_use(self, self->currently_writing.val.data_sz);
                return true;
            }
            // empty entries occupy no space in the cache file
            s->written_to_disk = true;
            s->pos_in_cache_file = -1;
            s->data_sz = 0;
        }
    }
    return false;
}

static bool
write_all(DiskCache *self, const uint8_t *p, size_t left, off_t *offset) {
    while (left > 0) {
        ssize_t n = pwrite(self->cache_file_fd, p, left, *offset);
        if (n < 0) {
            if (errno == EINTR || errno == EAGAIN) continue;
            perror("Failed to write to disk-cache file");
            return false;
        }
        if (n == 0) {
            fprintf(stderr, "Failed to write to disk-cache file with zero return\n");
            return false;
        }
        left -= n;
        p += n;
        *offset += n;
        self->end_of_data_offset = MAX(self->end_of_data_offset, *offset);
    }
    return true;
}

static bool
write_dirty_entry(DiskCache *self) {
    const uint8_t *data = self->currently_writing.val.data;
    const size_t sz = self->currently_writing.val.data_sz;
    if (self->currently_writing.val.pos_in_cache_file < 0) {
        self->currently_writing.val.pos_in_cache_file = self->end_of_data_offset;
        if (self->currently_writing.val.pos_in_cache_file < 0) {
            perror("Failed to seek in disk cache file");
            return false;
        }
    }
    off_t offset = self->currently_writing.val.pos_in_cache_file;
    bool ok = true;
    if (self->currently_writing.encrypted) {
        // chunk sizes must be multiples of the key size. Use large chunks to
        // keep the number of write syscalls low, falling back to a small stack
        // buffer if allocation fails.
        uint8_t stack_buf[16 * 1024];
        size_t chunk_sz = MIN(sz, (size_t)1024 * 1024);
        RAII_ALLOC(uint8_t, heap_buf, chunk_sz > sizeof(stack_buf) ? malloc(chunk_sz) : NULL);
        uint8_t *buf = heap_buf;
        if (!buf) {
            buf = stack_buf;
            chunk_sz = sizeof(stack_buf);
        }
        for (size_t done = 0; ok && done < sz; done += chunk_sz) {
            const size_t n = MIN(sz - done, chunk_sz);
            memcpy(buf, data + done, n);
            xor_data64(self->currently_writing.enc_key, buf, n);
            ok = write_all(self, buf, n, &offset);
        }
    } else ok = write_all(self, data, sz, &offset);
    if (!ok) self->currently_writing.val.pos_in_cache_file = -1;
    return ok;
}

static void
retire_currently_writing(DiskCache *self) {
    // The mutex is released while the actual write happens, so the entry we
    // just wrote could have been removed from the cache or had its data
    // replaced in the meantime. In that case the entry must not be marked as
    // written to disk (its current data is still only in RAM) and the space
    // used by the now stale data we just wrote has to be reclaimed.
    CacheValue *s = self->currently_writing.entry;
    self->currently_writing.entry = NULL;
    if (s && s->num_keys && s->generation == self->currently_writing.val.generation) {
        s->uses_encryption = self->currently_writing.encrypted;
        if (s->uses_encryption) memcpy(s->encryption_key, self->currently_writing.enc_key, sizeof(s->encryption_key));
        s->written_to_disk = true;
        s->pos_in_cache_file = self->currently_writing.val.pos_in_cache_file;
    } else if (self->currently_writing.val.pos_in_cache_file > -1 && self->currently_writing.val.data_sz) {
        add_hole(self, self->currently_writing.val.pos_in_cache_file, self->currently_writing.val.data_sz);
    }
    if (s) free_cache_value(s);
    clear_enc_key(self);
    free(self->currently_writing.val.data);
    self->currently_writing.val.data = NULL;
    self->currently_writing.val.data_sz = 0;
    self->currently_writing.val.generation = 0;
}

static void
wait_while_writes_paused(DiskCache *self) {
    // Testing only. Allows tests to deterministically interleave cache
    // operations with an in-flight write. Must be called with the lock held.
    while (UNLIKELY(self->pause_writes.requested) && !self->shutting_down) {
        self->pause_writes.active = true;
        mutex(unlock);
        struct timespec a = {.tv_nsec = MONOTONIC_T_1e6}, b; // 1ms sleep
        nanosleep(&a, &b);
        mutex(lock);
    }
    self->pause_writes.active = false;
}

static int
clear_disk_cache_with_lock_held(DiskCache *self) {
    vt_cleanup(&self->map);
    cleanup_holes(&self->holes);
    self->total_size = 0;
    self->owned_size = 0;
    self->end_of_data_offset = 0;
    if (self->cache_file_fd > -1) {
        if (ftruncate(self->cache_file_fd, 0) == -1) return errno;
    }
    return 0;
}

static void *
write_loop(void *data) {
    DiskCache *self = (DiskCache *)data;
    set_thread_name("DiskCacheWrite");
    struct pollfd fds[1] = {0};
    fds[0].fd = self->loop_data.wakeup_read_fd;
    fds[0].events = POLLIN;
    bool found_dirty_entry = false;

    while (!self->shutting_down) {
        mutex(lock);
        found_dirty_entry = find_cache_entry_to_write(self);
        size_t count = vt_size(&self->map);
        const bool encrypt = self->needs_encryption;
        mutex(unlock);
        if (found_dirty_entry) {
            if (encrypt) self->currently_writing.encrypted = secure_random_bytes(self->currently_writing.enc_key, sizeof(self->currently_writing.enc_key));
            write_dirty_entry(self);
            mutex(lock);
            wait_while_writes_paused(self);
            retire_currently_writing(self);
            mutex(unlock);
            continue;
        } else if (!count) {
            mutex(lock);
            count = vt_size(&self->map);
            if (!count) clear_disk_cache_with_lock_held(self); // failure to truncate is not fatal
            mutex(unlock);
        }

        if (poll(fds, 1, -1) > 0 && fds[0].revents & POLLIN) {
            drain_fd(fds[0].fd); // wakeup
        }
    }
    return 0;
}
// }}}

static bool
ensure_state(DiskCache *self) {
    int ret;
    if (self->fully_initialized) return true;
    if (!self->loop_data_inited) {
        if (!init_loop_data(&self->loop_data, 0)) {
            PyErr_SetFromErrno(PyExc_OSError);
            return false;
        }
        self->loop_data_inited = true;
    }
    if (!self->lock_inited) {
        if ((ret = pthread_mutex_init(&self->lock, NULL)) != 0) {
            PyErr_Format(PyExc_OSError, "Failed to create disk cache lock mutex: %s", strerror(ret));
            return false;
        }
        self->lock_inited = true;
    }

    if (!self->thread_started) {
        if ((ret = pthread_create(&self->write_thread, NULL, write_loop, self)) != 0) {
            PyErr_Format(PyExc_OSError, "Failed to start disk cache write thread with error: %s", strerror(ret));
            return false;
        }
        self->thread_started = true;
    }

    if (!self->cache_dir) {
        PyObject *kc = NULL, *cache_dir = NULL;
        kc = PyImport_ImportModule("kitty.constants");
        if (kc) {
            cache_dir = PyObject_CallMethod(kc, "cache_dir", NULL);
            if (cache_dir) {
                if (PyUnicode_Check(cache_dir)) {
                    self->cache_dir = strdup(PyUnicode_AsUTF8(cache_dir));
                    if (!self->cache_dir) PyErr_NoMemory();
                } else PyErr_SetString(PyExc_TypeError, "cache_dir() did not return a string");
            }
        }
        Py_CLEAR(kc);
        Py_CLEAR(cache_dir);
        if (PyErr_Occurred()) return false;
    }

    if (self->cache_file_fd < 0) {
        bool opened_securely;
        self->cache_file_fd = open_cache_file(self->cache_dir, &opened_securely);
        if (self->cache_file_fd < 0) {
            PyErr_SetFromErrnoWithFilename(PyExc_OSError, self->cache_dir);
            return false;
        }
        self->needs_encryption = !opened_securely;
    }
    vt_init(&self->map);
    vt_init(&self->holes.pos_map);
    vt_init(&self->holes.size_map);
    vt_init(&self->holes.end_pos_map);
    self->fully_initialized = true;
    return true;
}

static void
wakeup_write_loop(DiskCache *self) {
    if (self->thread_started) wakeup_loop(&self->loop_data, false, "disk_cache_write_loop");
}

static void
dealloc(DiskCache *self) {
    self->shutting_down = true;
    if (self->thread_started) {
        wakeup_write_loop(self);
        pthread_join(self->write_thread, NULL);
        self->thread_started = false;
    }
    if (self->currently_writing.entry) {
        free_cache_value(self->currently_writing.entry);
        self->currently_writing.entry = NULL;
    }
    if (self->lock_inited) {
        pthread_mutex_destroy(&self->lock);
        self->lock_inited = false;
    }
    if (self->loop_data_inited) {
        free_loop_data(&self->loop_data);
        self->loop_data_inited = false;
    }
    vt_cleanup(&self->map);
    cleanup_holes(&self->holes);
    if (self->cache_file_fd > -1) {
        safe_close(self->cache_file_fd, __FILE__, __LINE__);
        self->cache_file_fd = -1;
    }
    clear_enc_key(self);
    if (self->currently_writing.val.data) free(self->currently_writing.val.data);
    free(self->cache_dir);
    self->cache_dir = NULL;
    Py_TYPE(self)->tp_free((PyObject *)self);
}

static CacheValue *
create_cache_entry(void) {
    CacheValue *s = calloc(1, sizeof(CacheValue));
    if (!s) return (CacheValue *)PyErr_NoMemory();
    s->pos_in_cache_file = -2;
    s->num_keys = 1;
    s->refcnt = 1;
    return s;
}

// Whether the entry is stored under a key that is not borrowed, see disk_cache_alias()
static bool
is_owned(const CacheValue *s) {
    return s->num_keys > s->num_borrowed_keys;
}

// The key k of the entry s is to be removed, by the map, which decrements num_keys, see remove_key_of_cache_value()
static void
release_key(DiskCache *self, CacheKey k, CacheValue *s) {
    const bool was_owned = is_owned(s);
    if (k.borrowed) s->num_borrowed_keys--;
    if (was_owned && s->num_keys - 1 <= s->num_borrowed_keys) self->owned_size -= MIN(self->owned_size, s->data_sz);
}

// The entry s is stored under another key
static void
add_key(DiskCache *self, CacheValue *s, bool borrowed) {
    const bool was_owned = is_owned(s);
    s->num_keys++;
    s->refcnt++;
    if (borrowed) s->num_borrowed_keys++;
    if (!was_owned && is_owned(s)) self->owned_size += s->data_sz;
}

static bool
add_to_disk_cache_impl(DiskCache *self, const void *key, size_t key_sz, uint8_t *owned_data, size_t data_sz, bool memory_only, bool borrowed) {
    // On success ownership of owned_data passes to the cache, on failure the
    // caller retains ownership.
    CacheKey k = {.hash_key = (void *)key, .hash_keylen = key_sz, .borrowed = borrowed};
    bool ok = false;
    CacheValue *s;

    mutex(lock);
    cache_map_itr i = vt_get(&self->map, k);
    if (vt_is_end(i)) {
        k.hash_key = malloc(key_sz);
        if (!k.hash_key) {
            PyErr_NoMemory();
            goto end;
        }
        memcpy(k.hash_key, key, key_sz);
        if (!(s = create_cache_entry())) {
            free_cache_key(k);
            goto end;
        }
        if (vt_is_end(vt_insert(&self->map, k, s))) {
            free_cache_key(k);
            free_cache_value(s);
            PyErr_NoMemory();
            goto end;
        }
    } else if (i.data->val->num_keys > 1) {
        // The entry is shared with other keys, which keep its current data
        if (!(s = create_cache_entry())) goto end;
        release_key(self, i.data->key, i.data->val);
        remove_key_of_cache_value(i.data->val);
        i.data->val = s;
        i.data->key.borrowed = borrowed;
    } else {
        s = i.data->val;
        remove_from_disk(self, s);
        self->total_size -= MIN(self->total_size, s->data_sz);
        if (is_owned(s)) self->owned_size -= MIN(self->owned_size, s->data_sz);
        free(s->data);
        i.data->key.borrowed = borrowed;
    }
    s->num_borrowed_keys = borrowed ? 1 : 0;
    s->data = owned_data;
    s->data_sz = data_sz;
    s->generation = ++self->generation_counter;
    s->memory_only = memory_only;
    s->written_to_disk = memory_only;
    if (memory_only) s->pos_in_cache_file = -1;
    self->total_size += s->data_sz;
    if (is_owned(s)) self->owned_size += s->data_sz;
    ok = true;
end:
    mutex(unlock);
    if (!ok) return false;
    if (!memory_only) wakeup_write_loop(self);
    return true;
}

static bool
add_to_disk_cache_preflight(DiskCache *self, size_t key_sz) {
    if (!ensure_state(self)) return false;
    if (key_sz > MAX_KEY_SIZE) {
        PyErr_SetString(PyExc_KeyError, "cache key is too long");
        return false;
    }
    return true;
}

bool
add_to_disk_cache(PyObject *self_, const void *key, size_t key_sz, const void *data, size_t data_sz, bool memory_only) {
    DiskCache *self = (DiskCache *)self_;
    if (!add_to_disk_cache_preflight(self, key_sz)) return false;
    RAII_ALLOC(uint8_t, copied_data, malloc(MAX(data_sz, 1u)));
    if (!copied_data) {
        PyErr_NoMemory();
        return false;
    }
    memcpy(copied_data, data, data_sz);
    if (!add_to_disk_cache_impl(self, key, key_sz, copied_data, data_sz, memory_only, false)) return false;
    copied_data = NULL; // ownership transferred to the cache
    return true;
}

bool
add_to_disk_cache_move(PyObject *self_, const void *key, size_t key_sz, void **data, size_t data_sz, bool memory_only, bool borrowed) {
    DiskCache *self = (DiskCache *)self_;
    if (!add_to_disk_cache_preflight(self, key_sz)) return false;
    if (!add_to_disk_cache_impl(self, key, key_sz, *data, data_sz, memory_only, borrowed)) return false;
    *data = NULL; // ownership transferred to the cache
    return true;
}

bool
remove_from_disk_cache(PyObject *self_, const void *key, size_t key_sz) {
    DiskCache *self = (DiskCache *)self_;
    if (!ensure_state(self)) return false;
    if (key_sz > MAX_KEY_SIZE) {
        PyErr_SetString(PyExc_KeyError, "cache key is too long");
        return false;
    }
    CacheValue *s = NULL;
    CacheKey k = {.hash_key = (void *)key, .hash_keylen = key_sz};
    bool removed = false;

    mutex(lock);
    cache_map_itr i = vt_get(&self->map, k);
    if (!vt_is_end(i)) {
        removed = true;
        s = i.data->val;
        if (s->num_keys == 1) {
            remove_from_disk(self, s);
            self->total_size = (self->total_size > s->data_sz) ? self->total_size - s->data_sz : 0;
        }
        release_key(self, i.data->key, s);
        vt_erase_itr(&self->map, i);
    }
    mutex(unlock);
    wakeup_write_loop(self);
    return removed;
}

// Stores the entry of key under alias as well, without copying its data. The
// entry is kept until both keys are removed. Replacing the data of either key
// later does not change that of the other. The alias is borrowed: the entry
// counts in owned_size only while it has a key that is not, so that the
// entries kept for those who borrowed them do not count against the limits
// of the owner of the cache, see cache_size() in graphics.c.
bool
disk_cache_alias(PyObject *self_, const void *key, size_t key_sz, const void *alias, size_t alias_sz) {
    DiskCache *self = (DiskCache *)self_;
    if (!ensure_state(self)) return false;
    if (key_sz > MAX_KEY_SIZE || alias_sz > MAX_KEY_SIZE) {
        PyErr_SetString(PyExc_KeyError, "cache key is too long");
        return false;
    }
    CacheKey k = {.hash_key = (void *)key, .hash_keylen = key_sz}, a = {.hash_key = (void *)alias, .hash_keylen = alias_sz};
    bool ok = false;
    mutex(lock);
    cache_map_itr i = vt_get(&self->map, k);
    if (vt_is_end(i)) {
        PyErr_SetString(PyExc_KeyError, "No cached entry with specified key found");
        goto end;
    }
    CacheValue *s = i.data->val;
    cache_map_itr ai = vt_get(&self->map, a);
    if (!vt_is_end(ai)) {
        if (ai.data->val != s) {
            CacheValue *old = ai.data->val;
            if (old->num_keys == 1) {
                remove_from_disk(self, old);
                self->total_size -= MIN(self->total_size, old->data_sz);
            }
            release_key(self, ai.data->key, old);
            remove_key_of_cache_value(old);
            ai.data->val = s;
            ai.data->key.borrowed = true;
            add_key(self, s, true);
        }
        ok = true;
        goto end;
    }
    a.hash_key = malloc(alias_sz);
    if (!a.hash_key) {
        PyErr_NoMemory();
        goto end;
    }
    memcpy(a.hash_key, alias, alias_sz);
    a.borrowed = true;
    if (vt_is_end(vt_insert(&self->map, a, s))) {
        free_cache_key(a);
        PyErr_NoMemory();
        goto end;
    }
    add_key(self, s, true);
    ok = true;
end:
    mutex(unlock);
    return ok;
}

static int
clear_disk_cache(PyObject *self_) {
    // This is currently only used in testing
    DiskCache *self = (DiskCache *)self_;
    if (!ensure_state(self)) return 0;
    int saved_errno = 0;
    disk_cache_wait_for_write(self_, 0);
    mutex(lock);
    saved_errno = clear_disk_cache_with_lock_held(self);
    mutex(unlock);
    wakeup_write_loop(self);
    return saved_errno;
}

static void
read_from_cache_file(const DiskCache *self, off_t pos, size_t sz, void *dest) {
    uint8_t *p = dest;
    while (sz) {
        ssize_t n = pread(self->cache_file_fd, p, sz, pos);
        if (n > 0) {
            sz -= n;
            p += n;
            pos += n;
            continue;
        }
        if (n < 0) {
            if (errno == EINTR || errno == EAGAIN) continue;
            PyErr_SetFromErrnoWithFilename(PyExc_OSError, self->cache_dir);
            break;
        }
        if (n == 0) {
            PyErr_SetString(PyExc_OSError, "Disk cache file truncated");
            break;
        }
    }
}

static void
read_from_cache_entry(const DiskCache *self, const CacheValue *s, void *dest) {
    size_t sz = s->data_sz;
    if (!sz) return;
    off_t pos = s->pos_in_cache_file;
    if (pos < 0) {
        PyErr_SetString(PyExc_OSError, "Cache entry was not written, could not read from it");
        return;
    }
    read_from_cache_file(self, pos, sz, dest);
}

void *
read_from_disk_cache(PyObject *self_, const void *key, size_t key_sz, void *(allocator)(void *, size_t), void *allocator_data, bool store_in_ram) {
    DiskCache *self = (DiskCache *)self_;
    void *data = NULL;
    if (!ensure_state(self)) return data;
    if (key_sz > MAX_KEY_SIZE) {
        PyErr_SetString(PyExc_KeyError, "cache key is too long");
        return data;
    }
    CacheKey k = {.hash_key = (void *)key, .hash_keylen = key_sz};

    mutex(lock);
    cache_map_itr i = vt_get(&self->map, k);
    if (vt_is_end(i)) {
        PyErr_SetString(PyExc_KeyError, "No cached entry with specified key found");
        goto end;
    }
    CacheValue *s = i.data->val;
    data = allocator(allocator_data, s->data_sz);
    if (!data) {
        PyErr_NoMemory();
        goto end;
    }

    if (s->data) {
        memcpy(data, s->data, s->data_sz);
    } else if (self->currently_writing.val.data && self->currently_writing.entry == s && s->generation == self->currently_writing.val.generation) {
        memcpy(data, self->currently_writing.val.data, s->data_sz);
    } else {
        read_from_cache_entry(self, s, data);
        if (s->uses_encryption) xor_data64(s->encryption_key, data, s->data_sz);
    }
    if (store_in_ram && !s->data && s->data_sz) {
        void *copy = malloc(s->data_sz);
        if (copy) {
            memcpy(copy, data, s->data_sz);
            s->data = copy;
        }
    }
end:
    mutex(unlock);
    return data;
}

static size_t
disk_cache_clear_from_ram(PyObject *self_, bool(matches)(void *, void *key, unsigned keysz), void *data) {
    DiskCache *self = (DiskCache *)self_;
    size_t ans = 0;
    if (!ensure_state(self)) return ans;
    mutex(lock);
    cache_map_for_loop(i) {
        CacheValue *s = i.data->val;
        if (s->written_to_disk && !s->memory_only && s->data && matches(data, i.data->key.hash_key, i.data->key.hash_keylen)) {
            free(s->data);
            s->data = NULL;
            ans++;
        }
    }
    mutex(unlock);
    return ans;
}

bool
disk_cache_wait_for_write(PyObject *self_, monotonic_t timeout) {
    DiskCache *self = (DiskCache *)self_;
    if (!ensure_state(self)) return false;
    monotonic_t end_at = monotonic() + timeout;
    while (!timeout || monotonic() <= end_at) {
        bool pending = false;
        mutex(lock);
        cache_map_for_loop(i) {
            if (!i.data->val->written_to_disk) {
                pending = true;
                break;
            }
        }
        mutex(unlock);
        if (!pending) return true;
        wakeup_write_loop(self);
        struct timespec a = {.tv_nsec = 10L * MONOTONIC_T_1e6}, b; // 10ms sleep
        nanosleep(&a, &b);
    }
    return false;
}

size_t
disk_cache_owned_size(PyObject *self) {
    return ((DiskCache *)self)->owned_size;
}

size_t
disk_cache_num_cached_in_ram(PyObject *self_) {
    DiskCache *self = (DiskCache *)self_;
    unsigned long ans = 0;
    if (ensure_state(self)) {
        mutex(lock);
        cache_map_for_loop(i) {
            if (i.data->val->written_to_disk && i.data->val->data) ans++;
        }
        mutex(unlock);
    }
    return ans;
}


// The Python interface used only for testing {{{
#define PYWRAP(name) static PyObject *py##name(DiskCache *self, PyObject *args)
#define PA(fmt, ...) \
    if (!PyArg_ParseTuple(args, fmt, __VA_ARGS__)) return NULL;
PYWRAP(ensure_state) {
    (void)args;
    ensure_state(self);
    Py_RETURN_NONE;
}

static PyObject *
wait_for_write(PyObject *self, PyObject *args) {
    double timeout = 0;
    PA("|d", &timeout);
    if (disk_cache_wait_for_write(self, s_double_to_monotonic_t(timeout))) Py_RETURN_TRUE;
    Py_RETURN_FALSE;
}

static bool
wait_for_pause_state(DiskCache *self, bool active, monotonic_t timeout) {
    // Only used for testing. Note that the write thread holds the lock from
    // the moment it clears pause_writes.active until it has finished retiring
    // the entry it wrote, so observing active == false means the write has
    // been fully accounted for.
    monotonic_t end_at = monotonic() + timeout;
    while (monotonic() <= end_at) {
        mutex(lock);
        const bool is_active = self->pause_writes.active;
        mutex(unlock);
        if (is_active == active) return true;
        wakeup_write_loop(self);
        struct timespec a = {.tv_nsec = MONOTONIC_T_1e6}, b; // 1ms sleep
        nanosleep(&a, &b);
    }
    return false;
}

static PyObject *
pause_writes(PyObject *self_, PyObject *args UNUSED) {
    // Only used for testing. Makes the write thread stop just after writing an
    // entry to disk and just before it records the entry as written.
    DiskCache *self = (DiskCache *)self_;
    if (!ensure_state(self)) return NULL;
    mutex(lock);
    self->pause_writes.requested = true;
    mutex(unlock);
    Py_RETURN_NONE;
}

static PyObject *
set_needs_encryption(PyObject *self_, PyObject *val) {
    DiskCache *self = (DiskCache *)self_;
    if (!ensure_state(self)) return NULL;
    int b = PyObject_IsTrue(val);
    if (b < 0) return NULL;
    mutex(lock);
    self->needs_encryption = b;
    mutex(unlock);
    Py_RETURN_NONE;
}

static PyObject *
resume_writes(PyObject *self_, PyObject *args) {
    // Only used for testing. Returns after the write thread has resumed and
    // finished retiring the entry it was paused on.
    DiskCache *self = (DiskCache *)self_;
    double timeout = 20;
    PA("|d", &timeout);
    if (!ensure_state(self)) return NULL;
    mutex(lock);
    self->pause_writes.requested = false;
    mutex(unlock);
    if (wait_for_pause_state(self, false, s_double_to_monotonic_t(timeout))) Py_RETURN_TRUE;
    Py_RETURN_FALSE;
}

static PyObject *
wait_until_writes_paused(PyObject *self_, PyObject *args) {
    // Only used for testing
    DiskCache *self = (DiskCache *)self_;
    double timeout = 20;
    PA("|d", &timeout);
    if (!ensure_state(self)) return NULL;
    if (wait_for_pause_state(self, true, s_double_to_monotonic_t(timeout))) Py_RETURN_TRUE;
    Py_RETURN_FALSE;
}

static PyObject *
end_of_data_offset(PyObject *self_, PyObject *args UNUSED) {
    // Only used for testing
    DiskCache *self = (DiskCache *)self_;
    unsigned long long ans = 0;
    mutex(lock);
    if (self->cache_file_fd > -1) ans = MAX(0, self->end_of_data_offset);
    mutex(unlock);
    return PyLong_FromUnsignedLongLong(ans);
}

static PyObject *
clear(PyObject *self, PyObject *args UNUSED) {
    int saved_errno = clear_disk_cache(self);
    if (saved_errno) return PyErr_SetFromErrno(PyExc_OSError);
    Py_RETURN_NONE;
}

static PyObject *
holes(PyObject *self_, PyObject *args UNUSED) {
    DiskCache *self = (DiskCache *)self_;
    mutex(lock);
    RAII_PyObject(ans, PyFrozenSet_New(NULL));
    if (ans) {
        hole_pos_map_for_loop(i) {
            RAII_PyObject(t, Py_BuildValue("LL", (long long)i.data->key, (long long)i.data->val));
            if (!t || PySet_Add(ans, t) != 0) break;
        }
    }
    mutex(unlock);
    if (PyErr_Occurred()) return NULL;
    Py_INCREF(ans);
    return ans;
}


static PyObject *
add(PyObject *self, PyObject *args) {
    const char *key, *data;
    Py_ssize_t keylen, datalen;
    int memory_only = 0;
    PA("y#y#|p", &key, &keylen, &data, &datalen, &memory_only);
    if (!add_to_disk_cache(self, key, keylen, data, datalen, memory_only)) return NULL;
    Py_RETURN_NONE;
}

static PyObject *
pyalias(PyObject *self, PyObject *args) {
    const char *key, *alias;
    Py_ssize_t keylen, aliaslen;
    PA("y#y#", &key, &keylen, &alias, &aliaslen);
    if (!disk_cache_alias(self, key, keylen, alias, aliaslen)) return NULL;
    Py_RETURN_NONE;
}

static PyObject *
pyremove(PyObject *self, PyObject *args) {
    const char *key;
    Py_ssize_t keylen;
    PA("y#", &key, &keylen);
    bool removed = remove_from_disk_cache(self, key, keylen);
    if (PyErr_Occurred()) return NULL;
    if (removed) Py_RETURN_TRUE;
    Py_RETURN_FALSE;
}

typedef struct {
    PyObject *bytes;
} BytesWrapper;

static void *
bytes_alloc(void *x, size_t sz) {
    BytesWrapper *w = x;
    w->bytes = PyBytes_FromStringAndSize(NULL, sz);
    if (!w->bytes) return NULL;
    return PyBytes_AS_STRING(w->bytes);
}

PyObject *
read_from_disk_cache_python(PyObject *self, const void *key, size_t keysz, bool store_in_ram) {
    BytesWrapper w = {0};
    read_from_disk_cache(self, key, keysz, bytes_alloc, &w, store_in_ram);
    if (PyErr_Occurred()) {
        Py_CLEAR(w.bytes);
        return NULL;
    }
    return w.bytes;
}

static PyObject *
get(PyObject *self, PyObject *args) {
    const char *key;
    Py_ssize_t keylen;
    int store_in_ram = 0;
    PA("y#|p", &key, &keylen, &store_in_ram);
    return read_from_disk_cache_python(self, key, keylen, store_in_ram);
}

static bool
python_clear_predicate(void *data, void *key, unsigned keysz) {
    PyObject *ret = PyObject_CallFunction(data, "y#", key, keysz);
    if (ret == NULL) {
        PyErr_Print();
        return false;
    }
    bool ans = PyObject_IsTrue(ret);
    Py_DECREF(ret);
    return ans;
}

static PyObject *
remove_from_ram(PyObject *self, PyObject *callable) {
    if (!PyCallable_Check(callable)) {
        PyErr_SetString(PyExc_TypeError, "not a callable");
        return NULL;
    }
    return PyLong_FromUnsignedLong(disk_cache_clear_from_ram(self, python_clear_predicate, callable));
}

static PyObject *
num_cached_in_ram(PyObject *self, PyObject *args UNUSED) {
    return PyLong_FromUnsignedLong(disk_cache_num_cached_in_ram(self));
}


#define MW(name, arg_type) {#name, (PyCFunction)py##name, arg_type, NULL}
static PyMethodDef methods[] = {
    MW(ensure_state, METH_NOARGS),
    {"add", add, METH_VARARGS, NULL},
    {"remove", pyremove, METH_VARARGS, NULL},
    {"alias", pyalias, METH_VARARGS, NULL},
    {"remove_from_ram", remove_from_ram, METH_O, NULL},
    {"num_cached_in_ram", num_cached_in_ram, METH_NOARGS, NULL},
    {"get", get, METH_VARARGS, NULL},
    {"wait_for_write", wait_for_write, METH_VARARGS, NULL},
    {"pause_writes", pause_writes, METH_NOARGS, NULL},
    {"set_needs_encryption", set_needs_encryption, METH_O, NULL}, // testing only
    {"resume_writes", resume_writes, METH_VARARGS, NULL},
    {"wait_until_writes_paused", wait_until_writes_paused, METH_VARARGS, NULL},
    {"end_of_data_offset", end_of_data_offset, METH_NOARGS, NULL},
    {"clear", clear, METH_NOARGS, NULL},
    {"holes", holes, METH_NOARGS, NULL},

    {NULL} /* Sentinel */
};

static PyMemberDef members[] = {
    {"total_size", T_ULONGLONG, offsetof(DiskCache, total_size), READONLY, "total_size"},
    {"owned_size", T_ULONGLONG, offsetof(DiskCache, owned_size), READONLY, "owned_size"},
    {"small_hole_threshold", T_PYSSIZET, offsetof(DiskCache, small_hole_threshold), 0, "small_hole_threshold"},
    {"defrag_factor", T_UINT, offsetof(DiskCache, defrag_factor), 0, "defrag_factor"},
    {NULL},
};


PyTypeObject DiskCache_Type = {
    PyVarObject_HEAD_INIT(NULL, 0).tp_name = "fast_data_types.DiskCache",
    .tp_basicsize = sizeof(DiskCache),
    .tp_dealloc = (destructor)dealloc,
    .tp_flags = Py_TPFLAGS_DEFAULT,
    .tp_doc = "A disk based secure cache",
    .tp_methods = methods,
    .tp_members = members,
    .tp_new = new_diskcache_object,
};

INIT_TYPE(DiskCache)
PyObject *
create_disk_cache(void) {
    return new_diskcache_object(&DiskCache_Type, NULL, NULL);
}
// }}}
