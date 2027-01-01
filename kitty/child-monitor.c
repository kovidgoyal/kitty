/*
 * child-monitor.c
 * Copyright (C) 2017 Kovid Goyal <kovid at kovidgoyal.net>
 *
 * Distributed under terms of the GPL3 license.
 */

#include "loop-utils.h"
#include "safe-wrappers.h"
#include "state.h"
#include "gpu.h"
#include "threading.h"
#include "screen.h"
#include "monotonic.h"
#include <termios.h>
#include <unistd.h>
#include <fcntl.h>
#include <sys/ioctl.h>
#include <sys/wait.h>
#include <sys/socket.h>
#include <sys/un.h>
#include <signal.h>
#include <stdatomic.h>
#include <limits.h>
#ifdef __APPLE__
#include <sys/event.h>
#endif
extern PyTypeObject Screen_Type;

#if defined(__APPLE__) || defined(__OpenBSD__)
#define NO_SIGQUEUE 1
#endif

#ifdef DEBUG_EVENT_LOOP
#define EVDBG(...) timed_debug_print(__VA_ARGS__)
#else
#define EVDBG(...)
#endif

#define EXTRA_FDS 2
#ifndef MSG_NOSIGNAL
// Apple does not implement MSG_NOSIGNAL
#define MSG_NOSIGNAL 0
#endif
// Whether rendering is paced by render frames from the windowing system, see
// the render_interval option
#define USE_RENDER_FRAMES (global_state.has_render_frames && OPT(render_interval.sync_to_monitor))

typedef enum {
    SINGLE_INSTANCE_PEER,
    REMOTE_CONTROL_PEER,
    // The daemon of a domain, at the other end of a control connection. Every
    // message in either direction is preceded by its size as a 32 bit big
    // endian integer, and unlike for the other types, messages have no
    // responses as far as the talk thread is concerned.
    DOMAIN_PEER,
} PeerType;

typedef struct {
    char *data;
    size_t sz;
    id_type peer_id;
    PeerType peer_type;
    bool connection_closed;
} Message;

typedef struct {
    PyObject_HEAD

        PyObject *dump_callback,
        *update_screen, *death_notify;
    unsigned int count;
    bool shutting_down;
    pthread_t io_thread, talk_thread;

    int talk_fd, listen_fd;
    // Peer credentials can only be checked for UNIX sockets, so remember
    // which of the listening sockets are UNIX sockets.
    bool verify_talk_peer_uid, verify_listen_peer_uid;
    int benchmark_wakeup_fd;
    Message *messages;
    size_t messages_capacity, messages_count;
    LoopData io_loop_data;
    void (*parse_func)(void *, ParseData *, bool);
} ChildMonitor;


typedef struct {
    Screen *screen;
    bool needs_removal, child_died, close_requested;
    int fd;
    unsigned long id;
    // Zero when the program is not run by this process, but by the daemon of a
    // domain, fd is then a socket connected to the daemon.
    pid_t pid;
    int exit_status;
    // Set when something was written to the child and it has not sent anything since, cleared by the I/O thread
    atomic_bool reaction_expected;
} Child;

static const Child EMPTY_CHILD = {0};
#define screen_mutex(op, which) pthread_mutex_##op(&screen->which##_buf_lock);
#define children_mutex(op) pthread_mutex_##op(&children_lock);
#define talk_mutex(op) pthread_mutex_##op(&talk_lock);


static Child children[MAX_CHILDREN] = {{0}};
static Child scratch[MAX_CHILDREN] = {{0}};
static Child add_queue[MAX_CHILDREN] = {{0}}, remove_queue[MAX_CHILDREN] = {{0}}, remove_notify[MAX_CHILDREN] = {{0}};
// Set by the I/O thread when it wakes the main loop to parse input, cleared by the main
// thread before it parses. While set, newly read input needs no further wakeup, since
// the parse the main loop was woken for will consume it.
static atomic_bool input_wakeup_pending = false;
static size_t add_queue_count = 0, remove_queue_count = 0;
static struct pollfd children_fds[MAX_CHILDREN + EXTRA_FDS] = {{0}};
static pthread_mutex_t children_lock, talk_lock;
static bool kill_signal_received = false, reload_config_signal_received = false;
static ChildMonitor *the_monitor = NULL;

typedef struct {
    pid_t pid;
    int status;
} ReapedPID;

static pid_t monitored_pids[256] = {0};
static size_t monitored_pids_count = 0;
static ReapedPID reaped_pids[arraysz(monitored_pids)] = {{0}};
static size_t reaped_pids_count = 0;
// Processes can exit and be reaped before monitor_pid() is called for them, so
// remember the last few that were not being monitored
static ReapedPID unmonitored_pids[64] = {{0}};
static size_t unmonitored_pids_pos = 0;


// Main thread functions {{{

#define FREE_CHILD(x)     \
    Py_CLEAR((x).screen); \
    x = EMPTY_CHILD;

#define XREF_CHILD(x, OP) OP(x.screen);
#define INCREF_CHILD(x) XREF_CHILD(x, Py_INCREF)
#define DECREF_CHILD(x) XREF_CHILD(x, Py_DECREF)

// The max time to wait for events from the window system
// before ticking over the main loop. Negative values mean wait forever.
static monotonic_t maximum_wait = -1;

static void
set_maximum_wait(monotonic_t val) {
    if (val >= 0 && (val < maximum_wait || maximum_wait < 0)) maximum_wait = val;
}

// Frame pacing {{{
// The minimum interval between renders of an OS Window that are not paced by
// render frames, as happens soon after a resize on Wayland (120 FPS)
#define POST_RESIZE_MIN_RENDER_INTERVAL (MONOTONIC_T_1e9 / 120)
// The minimum interval between renders of an OS Window on macOS when the
// display link has stopped delivering render frames (60 FPS)
#define STALLED_RENDER_FRAMES_MIN_RENDER_INTERVAL (MONOTONIC_T_1e9 / 60)
// How often to retry rendering an OS Window whose buffers could not be swapped
#define SWAP_RETRY_INTERVAL (10 * MONOTONIC_T_1e6)
// The minimum interval between redraws used when syncing to the monitor
// without render frames, which is the default value of the removed
// repaint_delay option.
#define NO_RENDER_FRAMES_MIN_INTERVAL (10 * MONOTONIC_T_1e6)

// How long to wait after a render frame for a GPU surface that is not ready before waiting for the next frame instead,
// and how often to check if it is ready
#define SURFACE_READY_MAX_WAIT (4 * MONOTONIC_T_1e6)
#define SURFACE_READY_CHECK_INTERVAL (MONOTONIC_T_1e6 / 2)

// The minimum time between redraws of an OS Window
static monotonic_t
min_render_interval(void) {
    monotonic_t ans = OPT(render_interval.min_interval);
    // Without render frames, syncing to the monitor is done by blocking
    // buffer swaps, so throttle rendering to avoid the main loop spending
    // most of its time blocked in swaps.
    if (OPT(render_interval.sync_to_monitor) && !global_state.has_render_frames) ans = MAX(ans, NO_RENDER_FRAMES_MIN_INTERVAL);
    return ans;
}

// The smallest delay to use when waking up the main loop to draw the next frame of an animation.
// A max wait of zero causes key input processing to be slow, see https://github.com/kovidgoyal/kitty/pull/8066
static monotonic_t
animation_wakeup_floor(void) {
    return MAX(min_render_interval(), ms_to_monotonic_t(1ll));
}

// Ensure the main loop ticks again in time to draw the next frame of a continuous animation
static void
request_animation_frame(OSWindow *w) {
    // When syncing to the monitor, the next render frame wakes up the main
    // loop when it is time to draw the next frame.
    if (USE_RENDER_FRAMES) w->tick_on_render_frame = true;
    else set_maximum_wait(animation_wakeup_floor());
}

#ifdef __APPLE__
// How rendering is paced on macOS:
// 1) Continuous rendering requests a render frame after every render and waits for it. glfw delivers it a while after the
//    refresh, so that it has newer contents, unless frames take long to draw, see request_frame_render()
// 2) Occasional renders do not request a frame, the next render happens immediately, or after waiting for the rest of the
//    refresh period using a timer (pace_next_render)
// 3) Rendering also waits while the GPU surface is not ready, for a short time and then for the next frame. This is also
//    how the driver skips a refresh when frames wait for one another, see gpu/lag.h

// Renders with at least this much time between them are occasional
#define OCCASIONAL_RENDER_INTERVAL (40 * MONOTONIC_T_1e6)
// The number of renders in quick succession that are paced with a timer before switching to render frames
#define MAX_QUICK_RENDERS 3u
// No render is occasional for this long after user activity
#define USER_ACTIVITY_INTERVAL MONOTONIC_T_1e9
// The refresh rate can change and only frames report it, so request one at least this often
#define REFRESH_RATE_CHECK_INTERVAL MONOTONIC_T_1e9
// Running the display link for a single frame wakes up the process several times so it is not used after renders like
// cursor blinks, or output slower than the refresh rate, unless the user is active
static bool
is_occasional_render(OSWindow *w, monotonic_t now, monotonic_t previous_render_at) {
    if (w->tick_on_render_frame || now - MAX(w->cursor_blink_zero_time, w->last_mouse_activity_at) < USER_ACTIVITY_INTERVAL) return false;
    const monotonic_t gap = now - previous_render_at;
    if (gap >= OCCASIONAL_RENDER_INTERVAL) return true;
    const monotonic_t period = glfwCocoaGetFramePeriod(w->handle);
    if (period <= 0 || now - w->last_render_frame_received_at >= REFRESH_RATE_CHECK_INTERVAL) return false;
    if (gap >= period + period / 4) w->num_quick_renders = 0;
    return w->num_quick_renders++ < MAX_QUICK_RENDERS;
}
#endif

// Whether a render frame is requested after every render. On X11 frames are
// requested only when needed, since a pending frame request interferes with
// the GPU driver presenting buffers on some X servers, notably Xwayland,
// increasing latency.
#ifdef __APPLE__
#define RENDER_FRAMES_REQUESTED_LAZILY false
#else
#define RENDER_FRAMES_REQUESTED_LAZILY (!global_state.is_wayland)
#endif

#ifndef __APPLE__
// The time after which to render even if a frame requested lazily, see
// RENDER_FRAMES_REQUESTED_LAZILY, has not arrived. Some X servers, notably
// Xwayland, can fail to report vertical blanks for long periods. If frames
// have been arriving, a missing frame is a glitch, so wait only two frame
// periods, otherwise the window is likely hidden, so wait longer.
static monotonic_t
lazy_render_frame_deadline(OSWindow *w) {
    const monotonic_t period = os_window_frame_period(w);
    const bool frames_arriving = w->last_render_frame_received_at > 0 && w->render_frame_requested_at - w->last_render_frame_received_at < 4 * period;
    return w->render_frame_requested_at + (frames_arriving ? 2 * period : RENDER_FRAME_STALL_TIMEOUT);
}
#endif

// Report a stall in the delivery of render frames, at most once per stall, since
// stalls can last indefinitely, for example, while a Wayland window is hidden,
// during which this is called on every main loop wakeup
static void
report_render_frame_stall(OSWindow *w, monotonic_t waited) {
    if (!global_state.debug_rendering || w->render_frame_stall_reported) return;
    w->render_frame_stall_reported = true;
    if (global_state.is_wayland) {
        log_error("No render frame received in %.2f seconds", monotonic_t_to_s_double(waited));
    } else {
        log_error("No render frame received in %.2f seconds, rendering without them", monotonic_t_to_s_double(waited));
    }
}

static bool
no_render_frame_received_recently(OSWindow *w, monotonic_t now, monotonic_t max_wait) {
    bool ans = now - w->last_render_frame_received_at > max_wait;
    if (ans) report_render_frame_stall(w, max_wait);
    return ans;
}

// Returns true if the OS Window must not be rendered now, because of the render_interval option
static bool
is_render_deferred_by_frame_pacing(OSWindow *w, monotonic_t now) {
    // Rendering must be retried till the buffers are swapped successfully,
    // for example, when the window is first shown.
    if (w->keep_rendering_till_swap) return false;
    const bool is_thumbnail = w->id == global_state.thumbnail_callback.os_window;
    if (!is_thumbnail) {
        const monotonic_t min_interval = min_render_interval();
        if (min_interval > 0 && w->last_rendered_at) {
            const monotonic_t since_last_render = now - w->last_rendered_at;
            if (since_last_render < min_interval) {
                set_maximum_wait(min_interval - since_last_render);
                return true;
            }
        }
    }
    if (USE_RENDER_FRAMES) {
        bool skip_refresh = false;
        if (w->render_state != RENDER_FRAME_REQUESTED && !gpu_surface_is_ready(w->gpu_surface, &skip_refresh)) {
            // The window system often finishes using a frame a moment after a refresh, otherwise skip this refresh
            if (!skip_refresh && !is_thumbnail && now - w->last_render_frame_received_at < SURFACE_READY_MAX_WAIT) {
                set_maximum_wait(SURFACE_READY_CHECK_INTERVAL);
                return true;
            }
            request_frame_render(w);
        }
        if (w->render_state == RENDER_FRAME_READY) return false;
#ifndef __APPLE__
        if (RENDER_FRAMES_REQUESTED_LAZILY) {
            if (w->render_state == RENDER_FRAME_NOT_REQUESTED) {
                // Render immediately if at least a frame period has elapsed
                // since the last render, as then a vertical blank has happened since it.
                if (now - w->last_rendered_at >= os_window_frame_period(w)) return false;
                request_frame_render(w);
                if (w->render_state == RENDER_FRAME_READY) return false;
            }
            const monotonic_t deadline = lazy_render_frame_deadline(w);
            if (now >= deadline) {
                // Missing a frame while they are arriving is a glitch, only
                // report when the X server has stopped reporting vertical blanks
                if (deadline - w->render_frame_requested_at >= RENDER_FRAME_STALL_TIMEOUT) report_render_frame_stall(w, now - w->render_frame_requested_at);
                return false;
            }
            if (is_thumbnail) return false;
            set_maximum_wait(deadline - now);
            w->tick_on_render_frame = true;
            return true;
        }
#endif
        if (global_state.is_wayland) {
            // Never re-request frames on Wayland, as compositors legitimately withhold them
            // for hidden windows, see https://github.com/kovidgoyal/kitty/issues/10597
            if (w->render_state == RENDER_FRAME_NOT_REQUESTED) request_frame_render(w);
            else (void)no_render_frame_received_recently(w, now, RENDER_FRAME_STALL_TIMEOUT);
        } else {
            // Only reached on macOS, as frames are requested lazily on X11
            if (w->render_state == RENDER_FRAME_NOT_REQUESTED) {
                const monotonic_t wait = w->pace_next_render ? w->last_rendered_at + glfwCocoaGetFramePeriod(w->handle) - now : 0;
                if (wait > 0) set_maximum_wait(wait);
                return wait > 0 && !is_thumbnail;
            }
            // render_frame_requested_at is the time of the oldest unanswered request,
            // see request_frame_render()
            const monotonic_t stalled_at = w->render_frame_requested_at + RENDER_FRAME_STALL_TIMEOUT;
            if (now >= stalled_at) {
                // The display link has stopped delivering frames, for example, while the display
                // is asleep. Render without waiting for them, at a limited rate. Frames are
                // re-requested after every render, which lets glfw recreate a stuck display link.
                // No wakeup is scheduled here, so an idle window does not cause periodic wakeups.
                (void)no_render_frame_received_recently(w, now, RENDER_FRAME_STALL_TIMEOUT);
                if (is_thumbnail) return false;
                const monotonic_t since_last_render = now - w->last_rendered_at;
                if (since_last_render >= STALLED_RENDER_FRAMES_MIN_RENDER_INTERVAL) return false;
                set_maximum_wait(STALLED_RENDER_FRAMES_MIN_RENDER_INTERVAL - since_last_render);
                return true;
            }
            // Ensure the main loop wakes up to render if the frame never arrives
            set_maximum_wait(stalled_at - now);
        }
        if (is_thumbnail) return false;
        // dont respect render frames soon after a resize on Wayland as they cause flicker because
        // we want to fill the newly resized buffer ASAP, not at compositors convenience
        if (global_state.is_wayland && (now - w->viewport_resized_at) <= s_double_to_monotonic_t(1)) {
            // The first render after the resize is immediate, subsequent ones
            // are limited to a reasonable rate, otherwise continuous output
            // would be rendered as fast as possible during this period.
            if (w->last_rendered_at <= w->viewport_resized_at) return false;
            const monotonic_t since_last_render = now - w->last_rendered_at;
            if (since_last_render >= POST_RESIZE_MIN_RENDER_INTERVAL) return false;
            set_maximum_wait(POST_RESIZE_MIN_RENDER_INTERVAL - since_last_render);
        }
        w->tick_on_render_frame = true;
        return true;
    }
    if (global_state.is_wayland && !is_thumbnail) {
        // When not syncing to the monitor, frames are still requested after every render on Wayland,
        // since the compositor withholding them is how it signals that the window is hidden. Stop
        // rendering till it sends a frame, which wakes up the main loop.
        if (w->render_state == RENDER_FRAME_REQUESTED && now - w->render_frame_requested_at > RENDER_FRAME_STALL_TIMEOUT) {
            w->tick_on_render_frame = true;
            return true;
        }
    }
    return false;
}
// }}}

#define KITTY_HANDLED_SIGNALS SIGINT, SIGHUP, SIGTERM, SIGCHLD, SIGUSR1, SIGUSR2, 0

static void
mask_variadic_signals(int sentinel, ...) {
    sigset_t signals;
    sigemptyset(&signals);
    va_list valist;
    va_start(valist, sentinel);
    while (true) {
        int sig = va_arg(valist, int);
        if (sig == sentinel) break;
        sigaddset(&signals, sig);
    }
    va_end(valist);
#ifdef HAS_SIGNAL_FD
    sigprocmask(SIG_BLOCK, &signals, NULL);
#else
    struct sigaction act = {.sa_handler = SIG_IGN, .sa_flags = SA_RESTART, .sa_mask = signals};
    va_start(valist, sentinel);
    while (true) {
        int sig = va_arg(valist, int);
        if (sig == sentinel) break;
        sigaction(sig, &act, NULL);
    }
    va_end(valist);
#endif
}

static PyObject *
mask_kitty_signals_process_wide(PyObject *self UNUSED, PyObject *a UNUSED) {
    mask_variadic_signals(0, KITTY_HANDLED_SIGNALS);
    Py_RETURN_NONE;
}

static PyObject *
new_childmonitor_object(PyTypeObject *type, PyObject *args, PyObject UNUSED *kwds) {
    ChildMonitor *self;
    PyObject *dump_callback, *death_notify;
    int talk_fd = -1, listen_fd = -1;
    int ret;

    if (the_monitor) {
        PyErr_SetString(PyExc_RuntimeError, "Can have only a single ChildMonitor instance");
        return NULL;
    }
    if (!PyArg_ParseTuple(args, "OO|ii", &death_notify, &dump_callback, &talk_fd, &listen_fd)) return NULL;
    if ((ret = pthread_mutex_init(&children_lock, NULL)) != 0) {
        PyErr_Format(PyExc_RuntimeError, "Failed to create children_lock mutex: %s", strerror(ret));
        return NULL;
    }
    if ((ret = pthread_mutex_init(&talk_lock, NULL)) != 0) {
        PyErr_Format(PyExc_RuntimeError, "Failed to create talk_lock mutex: %s", strerror(ret));
        return NULL;
    }
    self = (ChildMonitor *)type->tp_alloc(type, 0);
    if (!init_loop_data(&self->io_loop_data, KITTY_HANDLED_SIGNALS)) return PyErr_SetFromErrno(PyExc_OSError);
    self->talk_fd = talk_fd;
    self->listen_fd = listen_fd;
    // Only processes running as the same user as us are allowed to talk to us
    // over UNIX sockets. In particular, the single instance socket is an
    // abstract UNIX socket on Linux, which any process on the system can
    // connect to.
    self->verify_talk_peer_uid = talk_fd > -1 && peer_credentials_are_available(talk_fd);
    self->verify_listen_peer_uid = listen_fd > -1 && peer_credentials_are_available(listen_fd);
    self->benchmark_wakeup_fd = -1;
    if (self == NULL) return PyErr_NoMemory();
    self->death_notify = death_notify;
    Py_INCREF(death_notify);
    if (dump_callback != Py_None) {
        self->dump_callback = dump_callback;
        Py_INCREF(dump_callback);
        self->parse_func = parse_worker_dump;
    } else self->parse_func = parse_worker;
    self->count = 0;
    children_fds[0].fd = self->io_loop_data.wakeup_read_fd;
    children_fds[1].fd = self->io_loop_data.signal_read_fd;
    children_fds[0].events = POLLIN;
    children_fds[1].events = POLLIN;
    children_fds[2].events = POLLIN;
    the_monitor = self;

    return (PyObject *)self;
}

static void
dealloc(ChildMonitor *self) {
    if (self->messages) {
        for (size_t i = 0; i < self->messages_count; i++) free(self->messages[i].data);
        free(self->messages);
        self->messages = NULL;
        self->messages_count = 0;
        self->messages_capacity = 0;
    }
    pthread_mutex_destroy(&children_lock);
    pthread_mutex_destroy(&talk_lock);
    Py_CLEAR(self->dump_callback);
    Py_CLEAR(self->death_notify);
    while (remove_queue_count) {
        remove_queue_count--;
        FREE_CHILD(remove_queue[remove_queue_count]);
    }
    while (add_queue_count) {
        add_queue_count--;
        FREE_CHILD(add_queue[add_queue_count]);
    }
    free_loop_data(&self->io_loop_data);
    Py_TYPE(self)->tp_free((PyObject *)self);
}

static PyObject *
handled_signals(ChildMonitor *self, PyObject *args UNUSED) {
    PyObject *ans = PyTuple_New(self->io_loop_data.num_handled_signals);
    if (ans) {
        for (Py_ssize_t i = 0; i < PyTuple_GET_SIZE(ans); i++) { PyTuple_SET_ITEM(ans, i, PyLong_FromLong((long)self->io_loop_data.handled_signals[i])); }
    }
    return ans;
}

static void
wakeup_io_loop(ChildMonitor *self, bool in_signal_handler) {
    wakeup_loop(&self->io_loop_data, in_signal_handler, "io_loop");
}

static void
wakeup_main_thread(ChildMonitor *self) {
    if (self->benchmark_wakeup_fd >= 0) {
        static const char byte = 1;
        ssize_t ret UNUSED = write(self->benchmark_wakeup_fd, &byte, 1);
    } else wakeup_main_loop();
}

static void *io_loop(void *data);
static void *talk_loop(void *data);
static void send_response_to_peer(id_type peer_id, const char *msg, size_t msg_sz, bool is_async_response);
static void wakeup_talk_loop(bool);
static bool add_peer_to_injection_queue(int peer_fd, int pipe_fd, PeerType type);
static int start_talk_thread(ChildMonitor *);
static bool talk_thread_started = false;

static bool
simple_read_from_pipe(int fd, void *data, size_t sz) {
    // read a small amount of data to a pipe handling only EINTR
    while (true) {
        ssize_t ret = read(fd, data, sz);
        if (ret == -1 && errno == EINTR) continue;
        return ret == (ssize_t)sz;
    }
}


static PyObject *
inject_peer(PyObject *s, PyObject *a) {
#define inject_peer_doc \
    "inject_peer(fd, is_domain=False) -> Start communication with a peer over the specified file descriptor. Takes ownership of the file descriptor."
    ChildMonitor *self = (ChildMonitor *)s;
    int fd, is_domain = 0;
    if (!PyArg_ParseTuple(a, "i|p", &fd, &is_domain)) return NULL;
    if (fd < 0) {
        PyErr_Format(PyExc_ValueError, "Invalid peer fd: %d", fd);
        return NULL;
    }
    const int err = start_talk_thread(self);
    if (err != 0) {
        safe_close(fd, __FILE__, __LINE__);
        errno = err;
        return PyErr_SetFromErrno(PyExc_OSError);
    }
    int fds[2] = {0};
    if (!self_pipe(fds, false)) {
        safe_close(fd, __FILE__, __LINE__);
        return PyErr_SetFromErrno(PyExc_OSError);
    }
    if (!add_peer_to_injection_queue(fd, fds[1], is_domain ? DOMAIN_PEER : REMOTE_CONTROL_PEER)) {
        safe_close(fd, __FILE__, __LINE__);
        safe_close(fds[0], __FILE__, __LINE__);
        safe_close(fds[1], __FILE__, __LINE__);
        PyErr_SetString(PyExc_RuntimeError, "Too many peers waiting to be injected");
        return NULL;
    }
    wakeup_talk_loop(false);
    id_type peer_id = 0;
    bool ok = simple_read_from_pipe(fds[0], &peer_id, sizeof(peer_id));
    safe_close(fds[0], __FILE__, __LINE__);
    if (!ok) {
        PyErr_SetString(PyExc_RuntimeError, "Failed to read peer id from self pipe");
        return NULL;
    }
    return PyLong_FromUnsignedLongLong(peer_id);
}

static PyObject *
start(PyObject *s, PyObject *a UNUSED) {
#define start_doc "start() -> Start the I/O thread"
    ChildMonitor *self = (ChildMonitor *)s;
    int ret;
    if (self->talk_fd > -1 || self->listen_fd > -1) {
        if ((errno = start_talk_thread(self)) != 0) return PyErr_SetFromErrno(PyExc_OSError);
    }
    ret = pthread_create(&self->io_thread, NULL, io_loop, self);
    if (ret != 0) return PyErr_Format(PyExc_OSError, "Failed to start I/O thread with error: %s", strerror(ret));

    Py_RETURN_NONE;
}

static PyObject *
wakeup(ChildMonitor *self, PyObject *args UNUSED) {
#define wakeup_doc "wakeup() -> wakeup the ChildMonitor I/O thread, forcing it to exit from poll() if it is waiting there."
    wakeup_io_loop(self, false);
    Py_RETURN_NONE;
}

static PyObject *
num_of_free_child_slots(ChildMonitor *self, PyObject *args UNUSED) {
#define num_of_free_child_slots_doc "num_of_free_child_slots() -> The number of times add_child() can be called before there are too many children"
    children_mutex(lock);
    size_t used = self->count + add_queue_count;
    children_mutex(unlock);
    return PyLong_FromSize_t(used < MAX_CHILDREN ? MAX_CHILDREN - used : 0);
}

static PyObject *
add_child(ChildMonitor *self, PyObject *args) {
#define add_child_doc "add_child(id, pid, fd, screen) -> Add a child. pid must be zero if the program is run by the daemon of a domain."
    children_mutex(lock);
    if (self->count + add_queue_count >= MAX_CHILDREN) {
        PyErr_SetString(PyExc_ValueError, "Too many children");
        children_mutex(unlock);
        return NULL;
    }
    add_queue[add_queue_count] = EMPTY_CHILD;
#define A(attr) &add_queue[add_queue_count].attr
    if (!PyArg_ParseTuple(args, "kiiO", A(id), A(pid), A(fd), A(screen))) {
        children_mutex(unlock);
        return NULL;
    }
#undef A
    INCREF_CHILD(add_queue[add_queue_count]);
    if (add_queue[add_queue_count].pid <= 0) {
        // When connecting to a program again, do not send it what was typed before. Also, the
        // previous connection can have ended in the middle of an escape code.
        Screen *screen = add_queue[add_queue_count].screen;
        reset_vt_parser(screen->vt_parser);
        screen_mutex(lock, write);
        screen->write_buf_start = screen->write_buf_used = screen->write_buf_unlimited_end = 0;
        screen_mutex(unlock, write);
    }
    add_queue_count++;
    children_mutex(unlock);
    wakeup_io_loop(self, false);
    Py_RETURN_NONE;
}

static const unsigned write_buf_limit = 100 * 1024 * 1024;
#define MAX_DIRECT_WRITE 256u
#define MAX_UNPARSED_TO_DELAY_RESPONSE 4096u

static void
compact_write_buf(Screen *screen) {
    const size_t start = screen->write_buf_start;
    if (!start) return;
    memmove(screen->write_buf, screen->write_buf + start, screen->write_buf_used - start);
    screen->write_buf_used -= start;
    screen->write_buf_unlimited_end = screen->write_buf_unlimited_end > start ? screen->write_buf_unlimited_end - start : 0;
    screen->write_buf_start = 0;
}

static bool
ensure_write_buf_space(Screen *screen, size_t sz, size_t limit) {
    if (screen->write_buf_sz - screen->write_buf_used >= sz) return true;
    const size_t pending = screen->write_buf_used - screen->write_buf_start;
    const size_t unlimited = screen->write_buf_unlimited_end > screen->write_buf_start ? screen->write_buf_unlimited_end - screen->write_buf_start : 0;
    if (pending - unlimited + sz > limit) return false;
    compact_write_buf(screen);
    if (screen->write_buf_sz - pending < sz) {
        screen->write_buf_sz = pending + sz;
        screen->write_buf = PyMem_RawRealloc(screen->write_buf, screen->write_buf_sz);
        if (screen->write_buf == NULL) { fatal("Out of memory."); }
    }
    return true;
}

// Must be called with the children mutex held
static Child *
child_with_id(ChildMonitor *self, id_type id) {
    for (size_t i = 0; i < self->count; i++) {
        if (children[i].id == id) return children + i;
    }
    // the I/O thread might not have noticed newly added children yet
    for (size_t i = 0; i < add_queue_count; i++) {
        if (add_queue[i].id == id) return add_queue + i;
    }
    return NULL;
}

static bool write_to_child(Child *child);
// The screen whose input is being parsed and whether responses to it are to be written after that
static Screen *screen_being_parsed = NULL;
static bool responses_pending = false;

// Must be called with the children and the write mutex held
static void
write_now(ChildMonitor *self, Child *child) {
    // Waking the I/O thread delays key presses and responses, noticeably so when the CPU is busy
    if (child->pid > 0 && child->screen->write_buf_used <= MAX_DIRECT_WRITE && write_to_child(child)) return;
    wakeup_io_loop(self, false);
}

// Must be called with the children and the write mutex held
static void
write_soon(ChildMonitor *self, Child *child) {
    // Responses to many queries are written together
    if (child->screen == screen_being_parsed && vt_parser_unparsed_size(child->screen->vt_parser) <= MAX_UNPARSED_TO_DELAY_RESPONSE) responses_pending = true;
    else if (global_state.parsing_input) wakeup_io_loop(self, false);
    else write_now(self, child);
}

static void
write_pending_responses(void) {
    if (!responses_pending) return;
    Screen *screen = screen_being_parsed;
    responses_pending = false;
    children_mutex(lock);
    Child *child = child_with_id(the_monitor, screen->window_id);
    if (child) {
        screen_mutex(lock, write);
        if (screen->write_buf_used) write_now(the_monitor, child);
        screen_mutex(unlock, write);
    }
    children_mutex(unlock);
}

#define schedule_write_to_child_generic(id, num, va_start, get_next_arg, va_end, found, too_much_data) \
    ChildMonitor *self = the_monitor;                                                                  \
    const char *data;                                                                                  \
    size_t szval, sz = 0;                                                                              \
    va_start(ap, num);                                                                                 \
    for (unsigned int i = 0; i < num; i++) {                                                           \
        get_next_arg(ap);                                                                              \
        sz += szval;                                                                                   \
    }                                                                                                  \
    va_end(ap);                                                                                        \
    children_mutex(lock);                                                                              \
    for (Child *child = child_with_id(self, id); child; child = NULL) {                                \
        Screen *screen = child->screen;                                                                \
        screen_mutex(lock, write);                                                                     \
        if (!ensure_write_buf_space(screen, sz, write_buf_limit)) {                                    \
            too_much_data = true;                                                                      \
            screen_mutex(unlock, write);                                                               \
            break;                                                                                     \
        }                                                                                              \
        found = true;                                                                                  \
        va_start(ap, num);                                                                             \
        for (unsigned int i = 0; i < num; i++) {                                                       \
            get_next_arg(ap);                                                                          \
            memcpy(screen->write_buf + screen->write_buf_used, data, szval);                           \
            screen->write_buf_used += szval;                                                           \
        }                                                                                              \
        va_end(ap);                                                                                    \
        if (screen->write_buf_sz > BUFSIZ && screen->write_buf_used < BUFSIZ) {                        \
            screen->write_buf_sz = BUFSIZ;                                                             \
            screen->write_buf = PyMem_RawRealloc(screen->write_buf, screen->write_buf_sz);             \
            if (screen->write_buf == NULL) { fatal("Out of memory."); }                                \
        }                                                                                              \
        if (screen->write_buf_used) write_soon(self, child);                                           \
        screen_mutex(unlock, write);                                                                   \
    }                                                                                                  \
    children_mutex(unlock);

void
schedule_write_to_child_if_possible(id_type id, const char *data, size_t sz, bool *found, bool *too_much_data, size_t keep_space) {
    children_mutex(lock);
    ChildMonitor *self = the_monitor;
    *found = false;
    *too_much_data = false;
    size_t limit = write_buf_limit > keep_space ? write_buf_limit - keep_space : 0;
    for (Child *child = child_with_id(self, id); child; child = NULL) {
        Screen *screen = child->screen;
        screen_mutex(lock, write);
        if (!ensure_write_buf_space(screen, sz, limit)) {
            *too_much_data = true;
            screen_mutex(unlock, write);
            break;
        }
        *found = true;
        memcpy(screen->write_buf + screen->write_buf_used, data, sz);
        screen->write_buf_used += sz;
        if (screen->write_buf_sz > BUFSIZ && screen->write_buf_used < BUFSIZ) {
            screen->write_buf_sz = BUFSIZ;
            screen->write_buf = PyMem_RawRealloc(screen->write_buf, screen->write_buf_sz);
            if (screen->write_buf == NULL) { fatal("Out of memory."); }
        }
        if (screen->write_buf_used) write_soon(self, child);
        screen_mutex(unlock, write);
    }
    children_mutex(unlock);
}

// Queue a reply that can be larger than write_buf_limit, such as the contents of
// the clipboard. It is queued all at once so that later replies cannot overtake
// it and so that it is never truncated. Returns false, queuing nothing, if the
// program has not yet read write_buf_limit bytes of what it was sent before.
bool
schedule_reply_to_child(id_type id, const struct iovec *parts, size_t num) {
    ChildMonitor *self = the_monitor;
    size_t sz = 0;
    for (size_t i = 0; i < num; i++) sz += parts[i].iov_len;
    bool queued = false;
    children_mutex(lock);
    Child *child = child_with_id(self, id);
    if (child) {
        Screen *screen = child->screen;
        screen_mutex(lock, write);
        if (screen->write_buf_used - screen->write_buf_start <= write_buf_limit && ensure_write_buf_space(screen, sz, SIZE_MAX)) {
            for (size_t i = 0; i < num; i++) {
                memcpy(screen->write_buf + screen->write_buf_used, parts[i].iov_base, parts[i].iov_len);
                screen->write_buf_used += parts[i].iov_len;
            }
            screen->write_buf_unlimited_end = screen->write_buf_used;
            queued = true;
            if (screen->write_buf_used) wakeup_io_loop(self, false);
        }
        screen_mutex(unlock, write);
    }
    children_mutex(unlock);
    return queued;
}

bool
schedule_write_to_child(id_type id, unsigned num, ...) {
    va_list ap;
    bool too_much_data = false, found = false;
#define get_next_arg(ap)             \
    data = va_arg(ap, const char *); \
    szval = va_arg(ap, size_t);
    schedule_write_to_child_generic(id, num, va_start, get_next_arg, va_end, found, too_much_data);
#undef get_next_arg
    if (too_much_data) log_error("Too much data being written to child with id: %llu dropping it", id);
    return found;
}

bool
schedule_write_to_child_python(id_type id, const char *prefix, PyObject *ap, const char *suffix) {
    if (!PyTuple_Check(ap)) return false;
    bool has_prefix = prefix && prefix[0], has_suffix = suffix && suffix[0];
    const size_t extra = (has_prefix ? 1 : 0) + (has_suffix ? 1 : 0);
    size_t num = PyTuple_GET_SIZE(ap) + extra;
    Py_ssize_t pidx;
#define py_start(ap, num) pidx = 0;
#define py_end(ap) pidx = 0;
#define get_next_arg(ap)                                                                                     \
    {                                                                                                        \
        size_t pidxf = pidx++;                                                                               \
        if (pidxf == 0 && has_prefix) {                                                                      \
            data = prefix;                                                                                   \
            szval = strlen(prefix);                                                                          \
        } else {                                                                                             \
            if (has_prefix) pidxf--;                                                                         \
            if (has_suffix && pidxf >= (size_t)PyTuple_GET_SIZE(ap)) {                                       \
                data = suffix;                                                                               \
                szval = strlen(suffix);                                                                      \
            } else {                                                                                         \
                PyObject *t = PyTuple_GET_ITEM(ap, pidxf);                                                   \
                if (PyBytes_Check(t)) {                                                                      \
                    data = PyBytes_AS_STRING(t);                                                             \
                    szval = PyBytes_GET_SIZE(t);                                                             \
                } else {                                                                                     \
                    Py_ssize_t usz;                                                                          \
                    data = PyUnicode_AsUTF8AndSize(t, &usz);                                                 \
                    szval = usz;                                                                             \
                    if (!data) fatal("Failed to convert object to bytes in schedule_write_to_child_python"); \
                }                                                                                            \
            }                                                                                                \
        }                                                                                                    \
    }
    bool found = false, too_much_data = false;
    schedule_write_to_child_generic(id, num, py_start, get_next_arg, py_end, found, too_much_data);
    if (too_much_data) log_error("Too much data being written to child with id: %llu dropping it", id);
    return found;
#undef py_start
#undef py_end
#undef get_next_arg
}

static PyObject *
needs_write(ChildMonitor UNUSED *self, PyObject *args) {
#define needs_write_doc "needs_write(id, data) -> Queue data to be written to child."
    unsigned long id;
    Py_buffer buf;
    if (!PyArg_ParseTuple(args, "ky*", &id, &buf)) return NULL;
    if (schedule_write_to_child(id, 1, buf.buf, (size_t)buf.len)) { Py_RETURN_TRUE; }
    Py_RETURN_FALSE;
}

static PyObject *
needs_write_reply(ChildMonitor UNUSED *self, PyObject *args) {
#define needs_write_reply_doc \
    "needs_write_reply(id, data) -> Queue a reply that can be larger than the write buffer limit. Returns False if nothing was queued."
    unsigned long long id;
    Py_buffer buf;
    if (!PyArg_ParseTuple(args, "Ky*", &id, &buf)) return NULL;
    const struct iovec part = {.iov_base = buf.buf, .iov_len = buf.len};
    const bool queued = schedule_reply_to_child(id, &part, 1);
    PyBuffer_Release(&buf);
    return Py_NewRef(queued ? Py_True : Py_False);
}

static PyObject *
shutdown_monitor(ChildMonitor *self, PyObject *a UNUSED) {
#define shutdown_monitor_doc "shutdown_monitor() -> Shutdown the monitor loop."
    self->shutting_down = true;
    wakeup_talk_loop(false);
    wakeup_io_loop(self, false);
    int ret = pthread_join(self->io_thread, NULL);
    if (ret != 0) return PyErr_Format(PyExc_OSError, "Failed to join() I/O thread with error: %s", strerror(ret));
    if (talk_thread_started) {
        ret = pthread_join(self->talk_thread, NULL);
        if (ret != 0) return PyErr_Format(PyExc_OSError, "Failed to join() talk thread with error: %s", strerror(ret));
    }
    talk_thread_started = false;
    Py_RETURN_NONE;
}

static PyObject *
set_wakeup_fd(ChildMonitor *self, PyObject *args) {
#define set_wakeup_fd_doc "set_wakeup_fd(fd) -> Set a fd to write to instead of waking the main loop (for benchmarking and testing)."
    int fd;
    if (!PyArg_ParseTuple(args, "i", &fd)) return NULL;
    self->benchmark_wakeup_fd = fd;
    Py_RETURN_NONE;
}

static bool parse_input(ChildMonitor *self);

static PyObject *
parse_input_once(ChildMonitor *self, PyObject *a UNUSED) {
#define parse_input_once_doc "parse_input_once() -> Call parse_input once. Returns True if any input was consumed."
    global_state.parsing_input = true; // as in process_global_state()
    const bool input_read = parse_input(self);
    global_state.parsing_input = false;
    return Py_NewRef(input_read ? Py_True : Py_False);
}

static void
wakeup_io_loop_for_write_space(void *self) {
    wakeup_io_loop((ChildMonitor *)self, false);
}

static bool
do_parse(ChildMonitor *self, Screen *screen, monotonic_t now, bool flush) {
    ParseData pd = {.dump_callback = self->dump_callback, .now = now, .write_space_created = wakeup_io_loop_for_write_space, .write_space_created_data = self};
    const bool had_url_highlight = screen->url_ranges.count > 0;
    const MouseShape pointer_shape_before = screen_pointer_shape(screen);
    pd.input_parsed = write_pending_responses;
    screen_being_parsed = screen;
    self->parse_func(screen, &pd, flush);
    write_pending_responses();
    screen_being_parsed = NULL;
    // Apply pointer shape changes once per parse and only if the shape
    // actually changed, so that a program doing a pop followed by a push of
    // the same shape does not touch the OS pointer, which would restart
    // animated pointers. This also handles switching to/from the alternate
    // screen, which has its own pointer shape stack.
    if (screen_pointer_shape(screen) != pointer_shape_before) update_pointer_shape_for_kitty_window(screen->window_id);
    if (had_url_highlight && !screen->url_ranges.count) link_hover_cleared_by_output(screen);
    // the history has live readers only while a live scrollback pager runs
    if (UNLIKELY(screen->historybuf->live) && pd.input_read) screen_wake_live_readers(screen);
    if (pd.input_read && screen->paused_rendering.expires_at) set_maximum_wait(MAX(0, screen->paused_rendering.expires_at - now));
    // A pass parses a bounded amount of input, so that rendering and event handling
    // happen during a continuous stream. Parse the rest on the next loop iteration.
    if (pd.has_pending_input) set_maximum_wait(0);
    return pd.input_read;
}

static bool
parse_input(ChildMonitor *self) {
    // Parse all available input that was read in the I/O thread.
    size_t count = 0, remove_count = 0;
    bool input_read = false, reload_config_called = false;
    monotonic_t now = monotonic();
    // Must happen before the input is parsed, see input_wakeup_pending
    atomic_store(&input_wakeup_pending, false);
    children_mutex(lock);
    while (remove_queue_count) {
        remove_queue_count--;
        remove_notify[remove_count] = remove_queue[remove_queue_count];
        INCREF_CHILD(remove_notify[remove_count]);
        remove_count++;
        FREE_CHILD(remove_queue[remove_queue_count]);
    }

    if (UNLIKELY(kill_signal_received || reload_config_signal_received)) {
        if (kill_signal_received) {
            global_state.quit_request = IMPERATIVE_CLOSE_REQUESTED;
            global_state.quit_cause = QUIT_CAUSE_SIGNAL;
            global_state.has_pending_closes = true;
            if (self->benchmark_wakeup_fd < 0) request_tick_callback();
            kill_signal_received = false;
        } else if (reload_config_signal_received) {
            reload_config_signal_received = false;
            reload_config_called = true;
        }
    }
    // Parse on signal turns too. The I/O thread does not wake the main loop again
    // for input it already woke it for, so skipping it here would stall it.
    count = self->count;
    for (size_t i = 0; i < count; i++) {
        scratch[i] = children[i];
        INCREF_CHILD(scratch[i]);
    }
    children_mutex(unlock);

    Message *msgs = NULL;
    size_t msgs_count = 0;
    talk_mutex(lock);
    if (UNLIKELY(self->messages_count)) {
        msgs = malloc(sizeof(Message) * self->messages_count);
        if (msgs) {
            memcpy(msgs, self->messages, sizeof(Message) * self->messages_count);
            msgs_count = self->messages_count;
        }
        memset(self->messages, 0, sizeof(Message) * self->messages_capacity);
        self->messages_count = 0;
    }
    talk_mutex(unlock);

    if (msgs_count) {
        for (size_t i = 0; i < msgs_count; i++) {
            Message *msg = msgs + i;
            PyObject *resp = NULL;
            if (msg->peer_type == DOMAIN_PEER) {
                if (msg->connection_closed) resp = PyObject_CallMethod(global_state.boss, "domain_connection_closed", "K", msg->peer_id);
                else resp = PyObject_CallMethod(global_state.boss, "domain_message_received", "Ky#", msg->peer_id, msg->data, (Py_ssize_t)msg->sz);
                free(msg->data);
                if (resp) Py_DECREF(resp);
                else PyErr_Print();
                continue;
            }
            if (msg->data) {
                resp = PyObject_CallMethod(
                    global_state.boss,
                    "peer_message_received",
                    "y#KO",
                    msg->data,
                    (int)msg->sz,
                    msg->peer_id,
                    msg->peer_type == REMOTE_CONTROL_PEER ? Py_True : Py_False);
                free(msg->data);
                if (!resp) PyErr_Print();
            }
            if (resp) {
                if (PyBytes_Check(resp)) send_response_to_peer(msg->peer_id, PyBytes_AS_STRING(resp), PyBytes_GET_SIZE(resp), false);
                else if (resp == Py_None) send_response_to_peer(msg->peer_id, NULL, 0, false);
                else if (resp == Py_True) send_response_to_peer(msg->peer_id, NULL, 0, true);
                Py_CLEAR(resp);
            } else send_response_to_peer(msg->peer_id, NULL, 0, false);
        }
        free(msgs);
        msgs = NULL;
    }

    while (remove_count) {
        // must be done while no locks are held, since the locks are non-recursive and
        // the python function could call into other functions in this module
        remove_count--;
        if (remove_notify[remove_count].screen && do_parse(self, remove_notify[remove_count].screen, now, true)) input_read = true;
        PyObject *t = PyObject_CallFunction(
            self->death_notify,
            "kOiO",
            remove_notify[remove_count].id,
            remove_notify[remove_count].child_died ? Py_True : Py_False,
            remove_notify[remove_count].exit_status,
            remove_notify[remove_count].close_requested ? Py_True : Py_False);
        if (t == NULL) PyErr_Print();
        else Py_DECREF(t);
        FREE_CHILD(remove_notify[remove_count]);
    }

    for (size_t i = 0; i < count; i++) {
        if (!scratch[i].needs_removal && do_parse(self, scratch[i].screen, now, false)) input_read = true;
        DECREF_CHILD(scratch[i]);
    }
    if (reload_config_called) { call_boss(load_config_file, NULL); }
    return input_read;
}

static bool
mark_child_for_close(ChildMonitor *self, id_type window_id) {
    bool found = false;
    children_mutex(lock);
    for (size_t i = 0; i < self->count; i++) {
        if (children[i].id == window_id) {
            children[i].needs_removal = true;
            children[i].close_requested = true;
            found = true;
            break;
        }
    }
    if (!found) {
        for (size_t i = 0; i < add_queue_count; i++) {
            if (add_queue[i].id == window_id) {
                add_queue[i].needs_removal = true;
                add_queue[i].close_requested = true;
                found = true;
                break;
            }
        }
    }
    children_mutex(unlock);
    wakeup_io_loop(self, false);
    return found;
}


static PyObject *
mark_for_close(ChildMonitor *self, PyObject *args) {
#define mark_for_close_doc "Mark a child to be removed from the child monitor"
    id_type window_id;
    if (!PyArg_ParseTuple(args, "K", &window_id)) return NULL;
    if (mark_child_for_close(self, window_id)) { Py_RETURN_TRUE; }
    Py_RETURN_FALSE;
}

static bool
pty_resize(int fd, struct winsize *dim) {
    while (true) {
        if (ioctl(fd, TIOCSWINSZ, dim) == -1) {
            if (errno == EINTR) continue;
            if (errno != EBADF && errno != ENOTTY) {
                log_error("Failed to resize tty associated with fd: %d with error: %s", fd, strerror(errno));
                return false;
            }
        }
        break;
    }
    return true;
}

static PyObject *
resize_pty(ChildMonitor *self, PyObject *args) {
#define resize_pty_doc "Resize the pty associated with the specified child"
    unsigned long window_id;
    struct winsize dim;
    int fd = -1;
    pid_t pid = 0;
    if (!PyArg_ParseTuple(args, "kHHHH", &window_id, &dim.ws_row, &dim.ws_col, &dim.ws_xpixel, &dim.ws_ypixel)) return NULL;
    children_mutex(lock);
#define FIND(queue, count)                   \
    {                                        \
        for (size_t i = 0; i < count; i++) { \
            if (queue[i].id == window_id) {  \
                fd = queue[i].fd;            \
                pid = queue[i].pid;          \
                break;                       \
            }                                \
        }                                    \
    }
    FIND(children, self->count);
    if (fd == -1) FIND(add_queue, add_queue_count);
    if (fd != -1) {
        // The fd of a program run by the daemon of a domain is a socket, not a
        // pty, its size is sent to the daemon instead. Linux fails the ioctl()
        // with ENOTTY but macOS with EOPNOTSUPP.
        if (pid != 0 && !pty_resize(fd, &dim)) PyErr_SetFromErrno(PyExc_OSError);
    } else log_error("Failed to send resize signal to child with id: %lu (children count: %u) (add queue: %zu)", window_id, self->count, add_queue_count);
    children_mutex(unlock);
    if (PyErr_Occurred()) return NULL;
    Py_RETURN_NONE;
}

bool
set_iutf8(int UNUSED fd, bool UNUSED on) {
#ifdef IUTF8
    struct termios attrs;
    if (tcgetattr(fd, &attrs) != 0) return false;
    if (on) attrs.c_iflag |= IUTF8;
    else attrs.c_iflag &= ~IUTF8;
    if (tcsetattr(fd, TCSANOW, &attrs) != 0) return false;
#endif
    return true;
}

static PyObject *
pyset_iutf8(ChildMonitor *self, PyObject *args) {
    id_type window_id;
    int on;
    PyObject *found = Py_False;
    if (!PyArg_ParseTuple(args, "Kp", &window_id, &on)) return NULL;
    children_mutex(lock);
    for (size_t i = 0; i < self->count; i++) {
        if (children[i].id == window_id) {
            found = Py_True;
            if (!set_iutf8(children_fds[EXTRA_FDS + i].fd, on & 1)) PyErr_SetFromErrno(PyExc_OSError);
            break;
        }
    }
    children_mutex(unlock);
    if (PyErr_Occurred()) return NULL;
    Py_INCREF(found);
    return found;
}

#undef FREE_CHILD
#undef INCREF_CHILD
#undef DECREF_CHILD

static bool
cursor_needs_render(Window *w) {
    return memcmp(&w->render_data.screen->last_rendered.cursor, &w->render_data.screen->cursor_render_info, sizeof(CursorRenderInfo)) != 0;
}

static void
carry_cursor_trail_to_tab(CursorTrail *dest, const CursorTrail *src) {
    // The trail follows the cursor into the newly active tab, and is rendered
    // so that it animates to the cursor there
    *dest = *src;
    dest->needs_render = true;
}

static bool
collect_cursor_info(CursorRenderInfo *ans, Window *w, monotonic_t now, OSWindow *os_window) {
    WindowRenderData *rd = &w->render_data;
    const Cursor *cursor;
    if (screen_is_overlay_active(rd->screen)) {
        // Do not force the cursor to be visible here for the sake of some programs that prefer it hidden
        cursor = &(rd->screen->overlay_line.original_line.cursor);
        ans->x = rd->screen->overlay_line.cursor_x;
        ans->y = rd->screen->overlay_line.ynum;
    } else {
        cursor = rd->screen->paused_rendering.expires_at ? &rd->screen->paused_rendering.cursor : rd->screen->cursor;
        ans->x = cursor->x;
        ans->y = cursor->y;
    }
    ans->is_visible = false;
    ans->multicursor_count = 0;
    ans->cursor_opacity = 1;
    ans->text_blink_opacity = 1;
    // Use the scroll position of the rendered frame so the cursor matches the frozen text while rendering is paused
    if (!rendered_scrolled_by(rd->screen)) {
        ans->multicursor_count = screen_multi_cursor_count(rd->screen);
        ans->is_visible = screen_is_cursor_visible(rd->screen);
    }
    const bool vi = rd->screen->vi_cursor.active;
    if (vi) {
        // Draw the real cursor at the vi position, which also hides it from the shell position
        ans->x = rd->screen->vi_cursor.x;
        ans->y = rd->screen->vi_cursor.y;
        ans->is_visible = true;
        ans->multicursor_count = 0;
    }
    if (!ans->is_visible && ans->multicursor_count == 0 && !rd->screen->sgr_blink_was_used) return cursor_needs_render(w);
    monotonic_t time_since_start_blink = now - os_window->cursor_blink_zero_time;
    const bool allow_blinking = OPT(cursor_blink_interval) > 0;
    const bool blink_has_ceased = OPT(cursor_stop_blinking_after) != 0 && time_since_start_blink > OPT(cursor_stop_blinking_after);
    const bool cursor_blinking = !vi && !cursor->non_blinking && os_window->is_focused;
    float blink_opacity = 1.f;
    if (allow_blinking && !blink_has_ceased && (cursor_blinking || rd->screen->sgr_blink_was_used)) {
        if (animation_is_valid(OPT(animation.cursor))) {
            monotonic_t duration = OPT(cursor_blink_interval) * 2;
            monotonic_t time_into_cycle = time_since_start_blink % duration;
            double frac_into_cycle = (double)time_into_cycle / (double)duration;
            blink_opacity = (float)apply_easing_curve(OPT(animation.cursor), frac_into_cycle, duration);
            set_maximum_wait(ANIMATION_SAMPLE_WAIT);
        } else {
            monotonic_t n = time_since_start_blink / OPT(cursor_blink_interval);
            blink_opacity = 1 - n % 2;
            set_maximum_wait((n + 1) * OPT(cursor_blink_interval) - time_since_start_blink);
        }
    }
    ans->text_blink_opacity = blink_opacity;
    ans->cursor_opacity = cursor_blinking ? blink_opacity : 1.0f;
    ans->shape = cursor->shape ? cursor->shape : OPT(cursor_shape);
    ans->is_focused = os_window->is_focused;
    return cursor_needs_render(w);
}

static void
change_menubar_title(PyObject *title UNUSED) {
#ifdef __APPLE__
    static PyObject *current_title = NULL;
    if (title != current_title) {
        current_title = title;
        if (title && OPT(macos_show_window_title_in) & MENUBAR) update_menu_bar_title(title);
    }
#endif
}

static void
sync_ime_position_with_cursor(OSWindow *os_window, Window *w) {
    // Key presses update the IME position but cursor motion caused by child
    // output, such as the echo of text committed by the IME, does not. Without
    // this the next composition starts with a stale anchor and its candidate
    // window flashes at the old position before jumping to the cursor.
    Screen *screen = w->render_data.screen;
    OverlayLine *ol = &screen->overlay_line;
    if (screen_is_overlay_active(screen)) {
        // During a composition the IME is anchored to the pre-edit text, see
        // render_overlay_line(), so resync with the cursor once it ends.
        ol->last_ime_cursor.valid = false;
        return;
    }
    const index_type x = screen_ime_anchor_x(screen), y = screen->cursor->y;
    if (ol->last_ime_cursor.valid && ol->last_ime_cursor.x == x && ol->last_ime_cursor.y == y) return;
    ol->last_ime_cursor.x = x;
    ol->last_ime_cursor.y = y;
    ol->last_ime_cursor.valid = true;
    // Redundant updates are dropped by the platform backends
    update_ime_state_in_os_window(os_window, w, 0);
}

static bool
prepare_to_render_os_window(
    OSWindow *os_window,
    monotonic_t now,
    unsigned int *active_window_id,
    color_type *active_window_bg,
    unsigned int *num_visible_windows,
    bool *all_windows_have_same_bg,
    bool scan_for_animated_images) {
#define TD os_window->tab_bar_render_data
    bool needs_render = os_window->needs_render;
    os_window->needs_render = false;
    bool was_previously_rendered_with_layers = os_window->needs_layers;
    os_window->needs_layers =
        (!global_state.supports_framebuffer_srgb || effective_os_window_alpha(os_window) < 1.f || os_window->live_resize.in_progress ||
         (background_image_for_os_window(os_window) != NULL) || os_window->shader_anim.has_active_shaders);
    if (TD.screen && os_window->num_tabs && !os_window->has_too_few_tabs) {
        if (!os_window->tab_bar_data_updated) {
            const OSWindowRef ref = os_window_ref(os_window);
            call_boss(update_tab_bar_data, "K", os_window->id);
            if (!(os_window = os_window_deref(ref))) return false;
            os_window->tab_bar_data_updated = true;
        }
        // we never render a cursor in the tab bar
        CursorRenderInfo *cri = &TD.screen->cursor_render_info;
        zero_at_ptr(cri);
        cri->x = TD.screen->cursor->x;
        cri->y = TD.screen->cursor->y;
        if (send_cell_data_to_gpu(TD.vao_idx, TD.screen, os_window)) needs_render = true;
        os_window->needs_layers = os_window->needs_layers || screen_needs_rendering_in_layers(os_window, NULL, TD.screen);
    }
    if (OPT(mouse_hide.hide_wait) > 0 && !is_mouse_hidden(os_window)) {
        if (now - os_window->last_mouse_activity_at >= OPT(mouse_hide.hide_wait)) hide_mouse(os_window);
        else set_maximum_wait(OPT(mouse_hide.hide_wait) - now + os_window->last_mouse_activity_at);
    }
    Tab *tab = os_window->tabs + os_window->active_tab;
    *active_window_bg = OPT(background);
    *all_windows_have_same_bg = true;
    *num_visible_windows = 0;
    color_type first_window_bg = 0;
    bool progress_bar_visible = false;
    os_window->needs_layers = os_window->needs_layers || (OPT(cursor_trail) && tab->cursor_trail.needs_render);
    for (unsigned int i = 0; i < tab->num_windows; i++) {
        Window *w = tab->windows + i;
#define WD w->render_data
        if (w->visible && WD.screen) {
            // Translucent floating windows must be blended with the windows below them
            if (w->float_z && w->float_opacity < 1.f) os_window->needs_layers = true;
            screen_check_pause_rendering(WD.screen, now);
            if (WD.screen->progress_state != PROGRESS_STATE_UNSET) progress_bar_visible = true;
            color_type window_bg =
                colorprofile_to_color(
                    WD.screen->color_profile, WD.screen->color_profile->overridden.default_bg, WD.screen->color_profile->configured.default_bg)
                    .rgb;
            // Floating windows draw their own padding and must not change how the other windows are drawn
            if (!w->float_z) {
                *num_visible_windows += 1;
                if (*num_visible_windows == 1) first_window_bg = window_bg;
                if (first_window_bg != window_bg) *all_windows_have_same_bg = false;
            }
            if (w->last_drag_scroll_at > 0) {
                if (now - w->last_drag_scroll_at >= ms_to_monotonic_t(20ll)) {
                    if (drag_scroll(w, os_window)) {
                        w->last_drag_scroll_at = now;
                        set_maximum_wait(ms_to_monotonic_t(20ll));
                        needs_render = true;
                    } else w->last_drag_scroll_at = 0;
                } else set_maximum_wait(now - w->last_drag_scroll_at);
            }
            bool is_active_window = i == tab->active_window;
            if (is_active_window) {
                *active_window_id = w->id;
                if (collect_cursor_info(&WD.screen->cursor_render_info, w, now, os_window)) needs_render = true;
                WD.screen->cursor_render_info.is_focused = os_window->is_focused;
                Window *tw = title_window_for_tab(tab);
                if (tw) set_os_window_title_from_window(tw, os_window);
                *active_window_bg = window_bg;
                {
                    // Fire events for shell integration command and alternate screen changes
                    // in the active window that happened since the last check. This is just
                    // a few integer comparisons per frame. The check time includes the
                    // change times seen, as input can be parsed after now was captured.
                    const Screen *scr = WD.screen;
                    const monotonic_t since = os_window->screen_state_checked_at;
                    monotonic_t latest = now;
#define CHECK(field, event)                                                         \
    if (scr->field > since) {                                                       \
        os_window->shader_anim_event_registry |= (1u << SHADER_ANIM_EVENT_##event); \
        latest = MAX(latest, scr->field);                                           \
    }
                    CHECK(command_state.started_at, COMMAND_START);
                    CHECK(command_state.finished_at, COMMAND_FINISH);
                    CHECK(alternate_screen.entered_at, ALTERNATE_SCREEN_ENTER);
                    CHECK(alternate_screen.exited_at, ALTERNATE_SCREEN_EXIT);
#undef CHECK
                    os_window->screen_state_checked_at = MAX(since, latest);
                }
            } else {
                if (WD.screen->cursor_render_info.render_even_when_unfocused) {
                    if (collect_cursor_info(&WD.screen->cursor_render_info, w, now, os_window)) needs_render = true;
                    WD.screen->cursor_render_info.is_focused = false;
                } else {
                    if (WD.screen->sgr_blink_was_used) {
                        if (collect_cursor_info(&WD.screen->cursor_render_info, w, now, os_window)) needs_render = true;
                        WD.screen->cursor_render_info.is_focused = false;
                    } else {
                        WD.screen->cursor_render_info.text_blink_opacity = 1;
                    }
                    WD.screen->cursor_render_info.cursor_opacity = 0;
                }
            }
            if (scan_for_animated_images) {
                monotonic_t min_gap;
                if (scan_active_animations(WD.screen->grman, now, &min_gap, true)) needs_render = true;
                if (min_gap < MONOTONIC_T_MAX) {
                    global_state.check_for_active_animated_images = true;
                    set_maximum_wait(min_gap);
                }
            }
            if (send_cell_data_to_gpu(WD.vao_idx, WD.screen, os_window)) needs_render = true;
            if (update_crop(&WD, os_window->fonts_data->fcm.cell_width, os_window->fonts_data->fcm.cell_height)) needs_render = true;
            if (is_active_window) {
                // After the upload: the drawn cursor column depends on its bidi maps
                if (global_state.ime_used && os_window->is_focused) sync_ime_position_with_cursor(os_window, w);
                if (OPT(cursor_trail)) {
                    if (os_window->last_active_tab != os_window->active_tab && os_window->last_active_tab < os_window->num_tabs) {
                        carry_cursor_trail_to_tab(&tab->cursor_trail, &os_window->tabs[os_window->last_active_tab].cursor_trail);
                        os_window->cursor_blink_zero_time = now;
                    }
                    bool was_rendering = tab->cursor_trail.needs_render;
                    if (update_cursor_trail(&tab->cursor_trail, w, now, os_window)) {
                        needs_render = true;
                        request_animation_frame(os_window);
                    } else if (OPT(cursor_trail) > now - WD.screen->cursor->position_changed_by_client_at) {
                        // If update_cursor_trail failed due to time threshold, the trail animation
                        // should be evaluated again shortly. Schedule next update when enough time
                        // has passed since the cursor was last moved.
                        set_maximum_wait(OPT(cursor_trail) - now + WD.screen->cursor->position_changed_by_client_at);
                    }
                    if (tab->cursor_trail.target_updated) os_window->shader_anim_event_registry |= (1u << SHADER_ANIM_EVENT_CURSOR_TRAIL_MOVE);
                    if (was_rendering && !tab->cursor_trail.needs_render) os_window->shader_anim_event_registry |= (1u << SHADER_ANIM_EVENT_CURSOR_TRAIL_STOP);
                }
            }
            if (w->banner.text) {
                if (now >= w->banner.expires_at) {
                    Py_CLEAR(w->banner.text);
                    needs_render = true;
                } else set_maximum_wait(w->banner.expires_at - now);
            }
            // Must be after send_cell_data_to_gpu() as that updates the graphics layers, which
            // determine whether there are images that need rendering in layers. Otherwise, a newly
            // placed image is not drawn until something else causes a re-render, see #10875
            os_window->needs_layers = os_window->needs_layers || screen_needs_rendering_in_layers(os_window, w, WD.screen);
            if (WD.screen->start_visual_bell_at | WD.screen->start_drag_overlay_at) needs_render = true;
            if (progress_bar_is_animating(WD.screen, now)) needs_render = true;
            // Prepare window title bar screen data for GPU
            WindowRenderData *trd = &w->window_title_render_data;
            if (trd->screen && trd->geometry.bottom > trd->geometry.top && trd->geometry.right > trd->geometry.left) {
                trd->screen->cursor_render_info.is_visible = false;
                if (send_cell_data_to_gpu(trd->vao_idx, trd->screen, os_window)) needs_render = true;
            }
        }
    }
    WindowRenderData *hints = &os_window->key_hint_render_data;
    if (hints->screen && can_show_key_hints(os_window)) {
        // Allocate only when needed and with the correct GPU context current.
        if (hints->vao_idx < 0) hints->vao_idx = create_cell_vao();
        zero_at_ptr(&hints->screen->cursor_render_info);
        if (send_cell_data_to_gpu(hints->vao_idx, hints->screen, os_window)) needs_render = true;
        os_window->needs_layers = os_window->needs_layers || screen_needs_rendering_in_layers(os_window, NULL, hints->screen);
    }
    // The active window background is used for the blank areas around the
    // other windows, which a floating window, that draws its own, must not change
    if (tab->active_window < tab->num_windows && tab->windows[tab->active_window].float_z)
        *active_window_bg = *num_visible_windows ? first_window_bg : OPT(background);
    if (OPT(cursor_stop_blinking_after) > 0) {
        monotonic_t time_since_last_activity = now - os_window->cursor_blink_zero_time;
        bool blink_has_ceased = time_since_last_activity > OPT(cursor_stop_blinking_after);
        if (blink_has_ceased && !os_window->user_is_idle) {
            os_window->user_is_idle = true;
            os_window->shader_anim_event_registry |= (1u << SHADER_ANIM_EVENT_USER_IDLE);
        } else if (!blink_has_ceased && OPT(cursor_blink_interval) <= 0 && os_window->shader_anim.has_active_shaders) {
            // cursor blinking is disabled so collect_cursor_info won't schedule a wakeup for
            // this deadline; do it here so user-idle fires on time
            set_maximum_wait(OPT(cursor_stop_blinking_after) - time_since_last_activity);
        }
    }
    if (progress_bar_visible != os_window->progress_bar_visible) {
        // Changes of the active tab and of which windows are visible count too
        os_window->progress_bar_visible = progress_bar_visible;
        os_window->shader_anim_event_registry |= 1u << (progress_bar_visible ? SHADER_ANIM_EVENT_PROGRESS_START : SHADER_ANIM_EVENT_PROGRESS_STOP);
    }
    {
        ShaderAnimEventMask events = os_window->shader_anim_event_registry;
        if (os_window->active_tab != os_window->last_active_tab)
            events |= (1u << SHADER_ANIM_EVENT_TAB_CHANGE) | (1u << SHADER_ANIM_EVENT_WINDOW_FOCUS_IN) | (1u << SHADER_ANIM_EVENT_WINDOW_FOCUS_OUT);
        if (*active_window_id && *active_window_id != os_window->last_active_window_id)
            events |= (1u << SHADER_ANIM_EVENT_WINDOW_FOCUS_IN) | (1u << SHADER_ANIM_EVENT_WINDOW_FOCUS_OUT);
        const ShaderAnimState before = os_window->shader_anim;
        monotonic_t min_step = update_custom_shader_animations(events, now, os_window);
        os_window->shader_anim_event_registry = 0;
        if (os_window->shader_anim.has_active_shaders) os_window->needs_layers = true;
        if (custom_shader_needs_render(&before, &os_window->shader_anim, events, now)) needs_render = true;
        // Wake up for the next animation frame and for the moment a duration
        // bounded animation expires. Static groups (animation_step 0) have
        // min_step == MONOTONIC_T_MAX and so schedule no periodic wakeup.
        if (min_step < MONOTONIC_T_MAX) set_maximum_wait(MAX(min_step, animation_wakeup_floor()));
        if (os_window->shader_anim.next_end_at < MONOTONIC_T_MAX) set_maximum_wait(os_window->shader_anim.next_end_at - now);
    }
    return needs_render || was_previously_rendered_with_layers != os_window->needs_layers;
}

static void
thumbnail_callback(OSWindow *os_window) {
    // Work on a copy of the request and clear it, as the Python callback can
    // issue the next request
    const __typeof__(global_state.thumbnail_callback) tc = global_state.thumbnail_callback;
    global_state.thumbnail_callback.os_window = 0;
    Region region = {.right = os_window->viewport_width, .bottom = os_window->viewport_height};
    if (tc.window) {
        Window *w = window_for_window_id(tc.window);
        if (!w) {
            // The window went away, fail the request so that requests queued after it are issued
            if (global_state.boss) {
                RAII_PyObject(r, PyObject_CallMethod(global_state.boss, tc.callback, "KKyII", os_window->id, tc.window, "", 0u, 0u));
                if (!r) PyErr_Print();
            }
            return;
        }
        region.left = w->render_data.geometry.left;
        region.top = w->render_data.geometry.top;
        region.right = w->render_data.geometry.right;
        region.bottom = w->render_data.geometry.bottom;
    } else {
        if (!tc.include_tab_bar) {
            Region central = {0}, tab_bar = {0};
            os_window_regions(os_window, &central, &tab_bar);
            if (tab_bar.bottom > tab_bar.top) region = central;
        }
    }
    unsigned vw = region.right - region.left, vh = region.bottom - region.top;
    unsigned thumb_w, thumb_h;
    if (tc.no_scaling) {
        thumb_w = vw;
        thumb_h = vh;
    } else {
        thumb_w = (unsigned)(vw * tc.scale);
        thumb_h = (unsigned)(vh * tc.scale);
        if (thumb_w > tc.max_width) {
            thumb_w = tc.max_width;
            thumb_h = (unsigned)(vh * ((double)tc.max_width / vw) + 0.5);
        }
        // zero means no scaling to take_screenshot_of_rectangular_region()
        thumb_w = MAX(1u, thumb_w);
        thumb_h = MAX(1u, thumb_h);
    }
    RAII_PyObject(pixels, PyBytes_FromStringAndSize(NULL, (Py_ssize_t)4 * thumb_w * thumb_h));
    if (pixels && global_state.boss) {
        take_screenshot_of_rectangular_region(os_window, region, (unsigned char *)PyBytes_AS_STRING(pixels), &thumb_w, &thumb_h, tc.no_scaling);
        _PyBytes_Resize(&pixels, (Py_ssize_t)4 * thumb_w * thumb_h);
        PyObject *r = PyObject_CallMethod(global_state.boss, tc.callback, "KKOII", os_window->id, tc.window, pixels, thumb_w, thumb_h);
        if (!r) PyErr_Print();
        else Py_DECREF(r);
    }
}

static void
render_prepared_os_window(
    OSWindow *os_window,
    unsigned int active_window_id,
    color_type active_window_bg,
    unsigned int num_visible_windows,
    bool all_windows_have_same_bg,
    monotonic_t now) {
    Tab *tab = os_window->tabs + os_window->active_tab;
#ifdef __APPLE__
    const monotonic_t previous_render_at = os_window->last_rendered_at;
    const bool skip_render_frame = USE_RENDER_FRAMES && is_occasional_render(os_window, now, previous_render_at);
#endif
    setup_os_window_for_rendering(os_window, tab, NULL, true, now);
    BorderRects *br = &tab->border_rects;
#define BORDER_ARGS active_window_bg, num_visible_windows, all_windows_have_same_bg, os_window
    draw_borders(br, 0, br->num_base_rects, BORDER_ARGS, NULL);
    if (TD.screen && os_window->num_tabs && !os_window->has_too_few_tabs) draw_cells(&TD, os_window, true, true, false, NULL, NULL, now);
    unsigned int num_of_visible_windows = 0;
    Window *active_window = NULL;
    // Floating windows do not change whether a window is shown alone
    for (unsigned int i = 0; i < tab->num_windows; i++) {
        if (tab->windows[i].visible && !tab->windows[i].float_z) num_of_visible_windows++;
    }
    // Floating windows come after all other windows, see set_floating_windows(),
    // they are drawn after the rounded borders of the other windows, each along
    // with its own borders and blank areas, so that they are on top.
    // The cursor trail is drawn at the stacking level of the active window: after
    // all other windows when the active window is not floating, as the trail can
    // cross other windows, otherwise right after the active floating window. So
    // floating windows above the active window hide its trail.
    bool drew_base_rounded_borders = false, drew_cursor_trail = false;
    const bool active_window_is_floating = tab->active_window < tab->num_windows && tab->windows[tab->active_window].float_z;
    for (unsigned int i = 0; i < tab->num_windows; i++) {
        Window *w = tab->windows + i;
        unsigned float_rects_start = 0, num_float_rects = 0;
        if (w->float_z) {
            if (!drew_base_rounded_borders) {
                drew_base_rounded_borders = true;
                draw_rounded_borders(br, 0, br->num_base_rects, BORDER_ARGS, NULL);
                if (!active_window_is_floating) {
                    drew_cursor_trail = true;
                    draw_cursor_trail_if_needed(tab, active_window);
                }
            }
            // The rects of each floating window are contiguous, after the base rects
            for (unsigned r = br->num_base_rects; r < br->num_border_rects; r++) {
                if (br->rect_buf[r].owner == w->id) {
                    float_rects_start = r;
                    while (r < br->num_border_rects && br->rect_buf[r].owner == w->id) r++;
                    num_float_rects = r - float_rects_start;
                    break;
                }
            }
        }
        if (w->visible && WD.screen) {
            bool is_active_window = i == tab->active_window;
            if (is_active_window) active_window = w;
            // The frame draws the shadow, padding and border of the floating window, around its cells
            if (num_float_rects) draw_rounded_borders(br, float_rects_start, num_float_rects, BORDER_ARGS, w);
            draw_cells(&WD, os_window, is_active_window, false, num_of_visible_windows == 1 && !w->float_z, w, NULL, now);
            if (WD.screen->start_visual_bell_at | WD.screen->start_drag_overlay_at) set_maximum_wait(ANIMATION_SAMPLE_WAIT);
            if (progress_bar_is_animating(WD.screen, now)) set_maximum_wait(ANIMATION_SAMPLE_WAIT);
            WindowRenderData *trd = &w->window_title_render_data;
            if (trd->screen && trd->geometry.right > trd->geometry.left && trd->geometry.bottom > trd->geometry.top)
                draw_cells(trd, os_window, i == tab->active_window, true, false, NULL, w, now);
            if (is_active_window && w->float_z) {
                drew_cursor_trail = true;
                draw_cursor_trail_if_needed(tab, active_window);
            }
        }
    }
    if (!drew_base_rounded_borders) draw_rounded_borders(br, 0, br->num_base_rects, BORDER_ARGS, NULL);
    if (!drew_cursor_trail) draw_cursor_trail_if_needed(tab, active_window);
#undef BORDER_ARGS
    WindowRenderData *hints = &os_window->key_hint_render_data;
    if (hints->screen && hints->vao_idx >= 0 && can_show_key_hints(os_window)) draw_cells(hints, os_window, true, true, false, NULL, NULL, now);
    setup_os_window_for_rendering(os_window, tab, active_window, false, now);
    if (global_state.thumbnail_callback.os_window == os_window->id) {
        const OSWindowRef ref = os_window_ref(os_window);
        thumbnail_callback(os_window);
        if (!(os_window = os_window_deref(ref))) return;
    }
    swap_window_buffers(os_window);
    os_window->last_active_tab = os_window->active_tab;
    os_window->last_num_tabs = os_window->num_tabs;
    os_window->last_active_window_id = active_window_id;
    os_window->focused_at_last_render = os_window->is_focused;
    if (os_window->redraw_count) os_window->redraw_count--;
#ifndef __APPLE__
    if (USE_RENDER_FRAMES && RENDER_FRAMES_REQUESTED_LAZILY) {
        // Request the next frame now only if an animation is waiting for it
        if (os_window->tick_on_render_frame) {
            request_frame_render(os_window);
            // Render the next frame even if the frame is never reported
            set_maximum_wait(MAX(0, lazy_render_frame_deadline(os_window) - monotonic()));
        } else os_window->render_state = RENDER_FRAME_NOT_REQUESTED;
    } else
#else
    if (skip_render_frame) {
        os_window->render_state = RENDER_FRAME_NOT_REQUESTED;
        os_window->pace_next_render = now - previous_render_at < OCCASIONAL_RENDER_INTERVAL;
    } else
#endif
        if (USE_RENDER_FRAMES || global_state.is_wayland) {
        // On Wayland, render frames are also requested when not syncing to the
        // monitor, as the compositor withholding them is how it signals that the
        // window is hidden, see is_render_deferred_by_frame_pacing()
        request_frame_render(os_window);
    }
#undef WD
#undef TD
}

bool
render_os_window(OSWindow *w, monotonic_t now, bool scan_for_animated_images, bool ignore_frame_pacing) {
    if (!w->num_tabs) return false;
    if (w->needs_mouse_hover_update) {
        // Done before rendering, once the changes to the layout are complete
        w->needs_mouse_hover_update = false;
        update_mouse_hover_for_os_window(w);
    }
    if (!should_os_window_be_rendered(w) && global_state.thumbnail_callback.os_window != w->id) {
        update_os_window_title(w);
        if (w->is_focused) change_menubar_title(w->window_title);
        return false;
    }
    if (!ignore_frame_pacing && is_render_deferred_by_frame_pacing(w, now)) return false;
    w->render_calls++;
    make_os_window_context_current(w);
    bool needs_render = w->redraw_count > 0 || w->live_resize.in_progress || global_state.thumbnail_callback.os_window == w->id;
    // The viewport is driver state shared by all surfaces with some GPU
    // drivers, such as Vulkan, so it must be set for this window every time,
    // as it may have been changed while another OS Window was current, for
    // example, by a resize of another OS Window. During a live resize the
    // viewport size is not updated until the resize completes, but the
    // surface already has the new size, which the overlay showing the
    // resizing text must cover.
    if (w->live_resize.in_progress && w->live_resize.width > 0 && w->live_resize.height > 0) set_gpu_viewport(w->live_resize.width, w->live_resize.height);
    else set_gpu_viewport(w->viewport_width, w->viewport_height);
    if (w->viewport_size_dirty) {
        w->viewport_size_dirty = false;
        needs_render = true;
    }
    unsigned int active_window_id = 0, num_visible_windows = 0;
    bool all_windows_have_same_bg = true;
    color_type active_window_bg = 0;
    if (!w->fonts_data) {
        log_error("No fonts data found for window id: %llu", w->id);
        return false;
    }
    // prepare_to_render_os_window() and render_prepared_os_window() call into Python
    const OSWindowRef ref = os_window_ref(w);
    if (prepare_to_render_os_window(w, now, &active_window_id, &active_window_bg, &num_visible_windows, &all_windows_have_same_bg, scan_for_animated_images))
        needs_render = true;
    if (!(w = os_window_deref(ref))) return false;
    if (w->last_active_window_id != active_window_id || w->last_active_tab != w->active_tab || w->focused_at_last_render != w->is_focused) needs_render = true;
    if (w->render_calls < 3 && background_image_for_os_window(w) != NULL) needs_render = true;
    if (w->software_rendering_banner.shown && !w->software_rendering_banner.done) {
        // Redraw the window without the banner once it expires
        const monotonic_t expires_at = w->software_rendering_banner.shown_at + SOFTWARE_RENDERING_BANNER_DURATION;
        if (now >= expires_at) {
            w->software_rendering_banner.done = true;
            needs_render = true;
        } else set_maximum_wait(expires_at - now);
    }
    if (needs_render) {
        render_prepared_os_window(w, active_window_id, active_window_bg, num_visible_windows, all_windows_have_same_bg, now);
        if (!(w = os_window_deref(ref))) return true;
    }
    if (w->is_focused) change_menubar_title(w->window_title);
    return needs_render;
}

// Set while render() runs, so that Python code it calls, such as for the tab bar,
// can share expensive data such as the process group map between renders.
static atomic_bool render_in_progress = false;

static void
render(monotonic_t now) {
    EVDBG("check_for_active_animated_images: %d\n", global_state.check_for_active_animated_images);
    const bool scan_for_animated_images = global_state.check_for_active_animated_images;
    global_state.check_for_active_animated_images = false;
    atomic_store(&render_in_progress, true);

    for (size_t i = 0; i < global_state.num_os_windows; i++) {
        OSWindow *w = global_state.os_windows + i;
#ifdef __APPLE__
        // rendering is done in cocoa_os_window_resized()
        if (w->live_resize.in_progress) continue;
#endif
        const OSWindowRef ref = os_window_ref(w);
        if (!render_os_window(w, now, scan_for_animated_images, false)) {
            // since we didn't scan the window for animations, force a rescan on next wakeup/render frame
            if (scan_for_animated_images) global_state.check_for_active_animated_images = true;
        }
        if (UNLIKELY(ref.generation != global_state.os_windows_generation)) {
            // OS Windows were added or removed by Python code called while rendering, continue after this one, wherever it
            // is now, or at the one that took its place if it was removed
            if (!(w = os_window_for_id(ref.id))) {
                i--; // wraps around for i == 0, which the loop increment undoes
                continue;
            }
            i = w - global_state.os_windows;
        }
        if (w->keep_rendering_till_swap) {
            debug_rendering("Re-rendering window %llu on the %u attempt since swap did not happen\n", w->id, w->keep_rendering_till_swap);
            set_maximum_wait(MAX(min_render_interval(), SWAP_RETRY_INTERVAL));
            w->needs_render = true;
            w->keep_rendering_till_swap--;
        }
    }
    atomic_store(&render_in_progress, false);
#undef TD
}


// Rendering tabs and windows that are not visible {{{

// Upload what is needed to draw the window, as prepare_to_render_os_window()
// does for the windows of the active tab, but without any of the side effects
// on the OS window. The cursor_render_info of the screen is changed, callers
// must restore it after drawing, as rendering normally does not set all of it
// for inactive windows.
static void
prepare_window_for_offscreen_rendering(OSWindow *os_window, Window *w, bool has_cursor, monotonic_t now) {
    Screen *screen = w->render_data.screen;
    CursorRenderInfo *cri = &screen->cursor_render_info;
    // Expired banners are normally removed when rendering, which does not happen for hidden windows
    if (w->banner.text && now >= w->banner.expires_at) Py_CLEAR(w->banner.text);
    screen_check_pause_rendering(screen, now);
    if (has_cursor || cri->render_even_when_unfocused) collect_cursor_info(cri, w, now, os_window);
    cri->is_focused = has_cursor;
    // No blinking, so that the cursor and blinking text are always visible
    cri->cursor_opacity = has_cursor || cri->render_even_when_unfocused ? 1 : 0;
    cri->text_blink_opacity = 1;
    send_cell_data_to_gpu(w->render_data.vao_idx, screen, os_window);
    update_crop(&w->render_data, os_window->fonts_data->fcm.cell_width, os_window->fonts_data->fcm.cell_height);
    WindowRenderData *trd = &w->window_title_render_data;
    if (trd->screen && trd->geometry.bottom > trd->geometry.top && trd->geometry.right > trd->geometry.left) {
        trd->screen->cursor_render_info.is_visible = false;
        send_cell_data_to_gpu(trd->vao_idx, trd->screen, os_window);
    }
}

static color_type
default_bg_for_window(const Window *w) {
    const ColorProfile *cp = w->render_data.screen->color_profile;
    return colorprofile_to_color(cp, cp->overridden.default_bg, cp->configured.default_bg).rgb;
}

static void
draw_title_bar_offscreen(OSWindow *os_window, const Window *w, bool is_active, monotonic_t now) {
    const WindowRenderData *trd = &w->window_title_render_data;
    if (trd->screen && trd->geometry.right > trd->geometry.left && trd->geometry.bottom > trd->geometry.top)
        draw_cells(trd, os_window, is_active, true, false, NULL, w, now);
}

// The windows of docks attached to the OS window are only in its active tab,
// but space is reserved for them in every tab. Draw the area of such a dock,
// that is, the window with the borders and the blank space around it.
static void
draw_os_window_dock_offscreen(OSWindow *os_window, Tab *active_tab, Window *w, monotonic_t now) {
    const CursorRenderInfo saved = w->render_data.screen->cursor_render_info;
    prepare_window_for_offscreen_rendering(os_window, w, false, now);
    const WindowGeometry *g = &w->render_data.geometry;
    const Viewport area = {
        .left = g->left - MIN(g->left, g->spaces.left),
        .top = g->top - MIN(g->top, g->spaces.top),
        .width = g->right - g->left + MIN(g->left, g->spaces.left) + g->spaces.right,
        .height = g->bottom - g->top + MIN(g->top, g->spaces.top) + g->spaces.bottom,
    };
    BorderRects *br = &active_tab->border_rects;
    // The number of windows is used only to choose the color of blank areas
#define BORDER_ARGS OPT(background), 1, true, os_window, NULL
    set_clip_rect(&area);
    draw_borders(br, 0, br->num_base_rects, BORDER_ARGS);
    set_clip_rect(NULL); // draw_cells() can set its own
    draw_cells(&w->render_data, os_window, false, false, false, w, NULL, now);
    draw_title_bar_offscreen(os_window, w, false, now);
    set_clip_rect(&area);
    draw_rounded_borders(br, 0, br->num_base_rects, BORDER_ARGS);
    set_clip_rect(NULL);
#undef BORDER_ARGS
    w->render_data.screen->cursor_render_info = saved;
}

// Draw the visible windows of the tab and their borders, as in
// render_prepared_os_window(), except for the window skip_window_id.
// saved_cursors must have space for the cursors of all windows in the tab.
static void
draw_tab_offscreen(OSWindow *os_window, Tab *tab, id_type skip_window_id, CursorRenderInfo *saved_cursors, monotonic_t now) {
    Window *active_window = tab->active_window < tab->num_windows ? tab->windows + tab->active_window : NULL;
    // The skipped window is typically a popup, show the window it was opened from as active
    if (active_window && active_window->id == skip_window_id) active_window = title_window_for_tab(tab);
    unsigned num_visible_windows = 0;
    bool all_windows_have_same_bg = true;
    color_type first_window_bg = OPT(background);
#define is_drawn(w) ((w)->visible && (w)->render_data.screen && (w)->id != skip_window_id)
    for (unsigned i = 0; i < tab->num_windows; i++) {
        Window *w = tab->windows + i;
        if (!is_drawn(w)) continue;
        saved_cursors[i] = w->render_data.screen->cursor_render_info;
        prepare_window_for_offscreen_rendering(os_window, w, w == active_window, now);
        if (w->float_z) continue;
        const color_type bg = default_bg_for_window(w);
        if (!num_visible_windows++) first_window_bg = bg;
        else if (bg != first_window_bg) all_windows_have_same_bg = false;
    }
    const color_type active_window_bg =
        active_window && is_drawn(active_window) && !active_window->float_z ? default_bg_for_window(active_window) : first_window_bg;
    BorderRects *br = &tab->border_rects;
#define BORDER_ARGS active_window_bg, num_visible_windows, all_windows_have_same_bg, os_window
    draw_borders(br, 0, br->num_base_rects, BORDER_ARGS, NULL);
    bool drew_base_rounded_borders = false;
    for (unsigned i = 0; i < tab->num_windows; i++) {
        Window *w = tab->windows + i;
        if (w->float_z && !drew_base_rounded_borders) {
            drew_base_rounded_borders = true;
            draw_rounded_borders(br, 0, br->num_base_rects, BORDER_ARGS, NULL);
        }
        if (!is_drawn(w)) continue;
        if (w->float_z) {
            unsigned start = br->num_base_rects, count = 0;
            while (start < br->num_border_rects && br->rect_buf[start].owner != w->id) start++;
            while (start + count < br->num_border_rects && br->rect_buf[start + count].owner == w->id) count++;
            if (count) draw_rounded_borders(br, start, count, BORDER_ARGS, w);
        }
        // The text of a window shown alone is never faded, whether or not the OS window is focused
        const bool is_active = w == active_window || (num_visible_windows == 1 && !w->float_z);
        draw_cells(&w->render_data, os_window, is_active, false, false, w, NULL, now);
        draw_title_bar_offscreen(os_window, w, w == active_window, now);
        w->render_data.screen->cursor_render_info = saved_cursors[i];
    }
    if (!drew_base_rounded_borders) draw_rounded_borders(br, 0, br->num_base_rects, BORDER_ARGS, NULL);
#undef BORDER_ARGS
}

static Window *
window_in_tab(Tab *tab, id_type window_id) {
    for (unsigned i = 0; i < tab->num_windows; i++) {
        if (tab->windows[i].id == window_id) return tab->windows + i;
    }
    return NULL;
}

// Convert from premultiplied alpha
static void
unpremultiply_pixels(uint8_t *p, size_t num_pixels) {
    for (const uint8_t *end = p + 4 * num_pixels; p < end; p += 4) {
        const unsigned a = p[3];
        if (!a || a == 255) continue;
        for (unsigned i = 0; i < 3; i++) p[i] = (uint8_t)MIN(255u, (p[i] * 255u + a / 2) / a);
    }
}

static PyObject *
capture_offscreen(PyObject *self UNUSED, PyObject *args) {
#define capture_offscreen_doc                                                                                                                  \
    "capture_offscreen(os_window_id, tab_id, window_id=0, max_width=0, max_height=0, skip_window_id=0, os_window_dock_ids=()) -> "             \
    "(RGBA pixels, width, height) | None\n\n"                                                                                                  \
    "Render a tab, without the tab bar, or only the window in it, if window_id is specified, and return the result. They need not be visible," \
    " nothing shown on screen changes. The result is scaled down to fit in max_width and max_height, when those are not zero."                 \
    " When both are zero the pixels are exactly those of the framebuffer, which has premultiplied alpha, otherwise, alpha is not"              \
    " premultiplied. When rendering a tab, the window skip_window_id is left out and the windows os_window_dock_ids, from the active tab,"     \
    " are added. Returns None if there is nothing to render. Use Tab.capture() instead of this function."
    unsigned long long os_window_id, tab_id, window_id = 0, skip_window_id = 0;
    unsigned max_width = 0, max_height = 0;
    PyObject *dock_ids = NULL;
    if (!PyArg_ParseTuple(args, "KK|KIIKO!", &os_window_id, &tab_id, &window_id, &max_width, &max_height, &skip_window_id, &PyTuple_Type, &dock_ids))
        return NULL;
    if (atomic_load(&render_in_progress)) {
        PyErr_SetString(PyExc_RuntimeError, "Cannot capture while rendering is in progress");
        return NULL;
    }
    OSWindow *os_window = os_window_for_id(os_window_id);
    if (!os_window || !os_window->handle || !os_window->gpu_surface || !os_window->fonts_data) Py_RETURN_NONE;
    const long vw = os_window->viewport_width, vh = os_window->viewport_height;
    Tab *tab = NULL;
    for (unsigned i = 0; i < os_window->num_tabs && !tab; i++) {
        if (os_window->tabs[i].id == tab_id) tab = os_window->tabs + i;
    }
    if (!tab || vw < 1 || vh < 1) Py_RETURN_NONE;
    Window *window = NULL;
    Region region = {.right = (unsigned)vw, .bottom = (unsigned)vh};
    if (window_id) {
        window = window_in_tab(tab, window_id);
        if (!window || !window->render_data.screen) Py_RETURN_NONE;
        const WindowGeometry *g = &window->render_data.geometry;
        region = (Region){.left = g->left, .top = g->top, .right = g->right, .bottom = g->bottom};
    } else {
        Region central = {0}, tab_bar = {0};
        os_window_regions(os_window, &central, &tab_bar);
        if (tab_bar.bottom > tab_bar.top) region = central;
        bool has_windows = false;
        for (unsigned i = 0; i < tab->num_windows && !has_windows; i++) has_windows = is_drawn(tab->windows + i);
        if (!has_windows) Py_RETURN_NONE;
    }
#undef is_drawn
    // Windows can extend beyond the OS window when it is very small
    region.right = MIN(region.right, (unsigned)vw);
    region.bottom = MIN(region.bottom, (unsigned)vh);
    if (region.right <= region.left || region.bottom <= region.top) Py_RETURN_NONE;
    const unsigned width = region.right - region.left, height = region.bottom - region.top;
    double scale = 1;
    if (max_width) scale = MIN(scale, (double)max_width / width);
    if (max_height) scale = MIN(scale, (double)max_height / height);
    const bool no_scaling = scale >= 1;
    unsigned thumb_w = no_scaling ? width : MAX(1u, (unsigned)(width * scale + 0.5)), thumb_h = no_scaling ? height : MAX(1u, (unsigned)(height * scale + 0.5));
    RAII_PyObject(pixels, PyBytes_FromStringAndSize(NULL, (Py_ssize_t)4 * thumb_w * thumb_h));
    if (!pixels) return NULL;
    RAII_ALLOC(CursorRenderInfo, saved_cursors, calloc(tab->num_windows, sizeof(CursorRenderInfo)));
    if (!saved_cursors) return PyErr_NoMemory();
    // Converted before rendering starts, so that errors need no cleanup of the rendering state
    const size_t num_docks = dock_ids && !window ? (size_t)PyTuple_GET_SIZE(dock_ids) : 0;
    RAII_ALLOC(Window *, docks, calloc(num_docks + 1, sizeof(Window *)));
    if (!docks) return PyErr_NoMemory();
    Tab *active_tab = os_window->tabs + os_window->active_tab;
    for (size_t i = 0; i < num_docks; i++) {
        const id_type id = PyLong_AsUnsignedLongLong(PyTuple_GET_ITEM(dock_ids, i));
        if (PyErr_Occurred()) return NULL;
        // Those in the tab itself are drawn along with its other windows
        if (active_tab != tab && (docks[i] = window_in_tab(active_tab, id)) && (!docks[i]->visible || !docks[i]->render_data.screen)) docks[i] = NULL;
    }

    const monotonic_t now = monotonic(), saved_maximum_wait = maximum_wait;
    const gpu_surface_t orig_surface = make_os_window_context_current(os_window);
    const bool needs_layers = os_window->needs_layers;
    os_window->needs_layers = true;
    start_offscreen_rendering(os_window, tab, !window || !window->float_z);
    if (window) {
        const CursorRenderInfo saved = window->render_data.screen->cursor_render_info;
        prepare_window_for_offscreen_rendering(os_window, window, tab->active_window < tab->num_windows && window == tab->windows + tab->active_window, now);
        draw_cells(&window->render_data, os_window, true, false, false, window, NULL, now);
        window->render_data.screen->cursor_render_info = saved;
    } else {
        for (size_t i = 0; i < num_docks; i++) {
            if (docks[i]) draw_os_window_dock_offscreen(os_window, active_tab, docks[i], now);
        }
        draw_tab_offscreen(os_window, tab, skip_window_id, saved_cursors, now);
    }
    finish_offscreen_rendering(os_window, tab, region, (unsigned char *)PyBytes_AS_STRING(pixels), &thumb_w, &thumb_h, no_scaling);
    os_window->needs_layers = needs_layers;
    // The changes to screens that were uploaded above are no longer reported as
    // changes the next time the OS window is rendered
    os_window->needs_render = true;
    maximum_wait = saved_maximum_wait;
    // Scaling already does this
    if (no_scaling && (max_width || max_height)) unpremultiply_pixels((uint8_t *)PyBytes_AS_STRING(pixels), (size_t)thumb_w * thumb_h);
    if (orig_surface) gpu_make_surface_current(orig_surface);
    return Py_BuildValue("OII", pixels, thumb_w, thumb_h);
}
// }}}

typedef struct {
    int fd;
    uint8_t *buf;
    size_t sz;
} ThreadWriteData;

static ThreadWriteData *
alloc_twd(size_t sz) {
    ThreadWriteData *data = calloc(1, sizeof(ThreadWriteData));
    if (data != NULL) {
        data->sz = sz;
        data->buf = malloc(sz);
        if (data->buf == NULL) {
            free(data);
            data = NULL;
        }
    }
    return data;
}

static void
free_twd(ThreadWriteData *x) {
    if (x != NULL) free(x->buf);
    free(x);
}

static PyObject *
sig_queue(PyObject *self UNUSED, PyObject *args) {
    int pid, signal, value;
    if (!PyArg_ParseTuple(args, "iii", &pid, &signal, &value)) return NULL;
#ifdef NO_SIGQUEUE
    if (kill(pid, signal) != 0) {
        PyErr_SetFromErrno(PyExc_OSError);
        return NULL;
    }
#else
    union sigval v;
    v.sival_int = value;
    if (sigqueue(pid, signal, v) != 0) {
        PyErr_SetFromErrno(PyExc_OSError);
        return NULL;
    }
#endif
    Py_RETURN_NONE;
}

static void
add_reaped_pid(pid_t pid, int status) {
    if (reaped_pids_count < arraysz(reaped_pids)) {
        reaped_pids[reaped_pids_count].status = status;
        reaped_pids[reaped_pids_count++].pid = pid;
    }
}

static bool
report_if_already_reaped(pid_t pid) {
    // a running process can have the pid of one that was reaped earlier
    if (kill(pid, 0) == 0 || errno != ESRCH) return false;
    for (size_t n = 1; n <= arraysz(unmonitored_pids); n++) { // newest first
        ReapedPID *q = unmonitored_pids + (unmonitored_pids_pos + arraysz(unmonitored_pids) - n) % arraysz(unmonitored_pids);
        if (q->pid == pid) {
            add_reaped_pid(pid, q->status);
            q->pid = 0;
            return true;
        }
    }
    return false;
}

static PyObject *
monitor_pid(PyObject *self UNUSED, PyObject *args) {
    int pid;
    bool ok = true, already_reaped = false;
    if (!PyArg_ParseTuple(args, "i", &pid)) return NULL;
    children_mutex(lock);
    if (report_if_already_reaped(pid)) {
        already_reaped = true;
    } else if (monitored_pids_count >= arraysz(monitored_pids)) {
        PyErr_SetString(PyExc_RuntimeError, "Too many monitored pids");
        ok = false;
    } else {
        monitored_pids[monitored_pids_count++] = pid;
    }
    children_mutex(unlock);
    if (!ok) return NULL;
    // the I/O thread then wakes the main loop, which reports it
    if (already_reaped) kill(getpid(), SIGCHLD);
    Py_RETURN_NONE;
}

static void
report_reaped_pids(void) {
    static ReapedPID pids[arraysz(reaped_pids)];
    size_t i = 0;
    children_mutex(lock);
    if (reaped_pids_count) {
        for (; i < reaped_pids_count && i < arraysz(pids); i++) { pids[i] = reaped_pids[i]; }
        reaped_pids_count = 0;
    }
    children_mutex(unlock);
    for (size_t n = 0; n < i; n++) { call_boss(on_monitored_pid_death, "li", (long)pids[n].pid, pids[n].status); }
}

static PyObject *
py_report_reaped_pids(PyObject *self UNUSED, PyObject *args UNUSED) {
    // Used at shutdown, after the I/O thread has stopped, to report pids it
    // reaped after the last tick of the main loop
    report_reaped_pids();
    if (PyErr_Occurred()) return NULL;
    Py_RETURN_NONE;
}

static void *
thread_write(void *x) {
    ThreadWriteData *data = (ThreadWriteData *)x;
    set_thread_name("KittyWriteStdin");
    int flags = fcntl(data->fd, F_GETFL, 0);
    if (flags == -1) {
        free_twd(data);
        return 0;
    }
    flags &= ~O_NONBLOCK;
    fcntl(data->fd, F_SETFL, flags);
    size_t pos = 0;
    while (pos < data->sz) {
        errno = 0;
        ssize_t nbytes = write(data->fd, data->buf + pos, data->sz - pos);
        if (nbytes < 0) {
            if (errno == EAGAIN || errno == EINTR) continue;
            break;
        }
        if (nbytes == 0) break;
        pos += nbytes;
    }
    if (pos < data->sz) { log_error("Failed to write all data to STDIN of child process with error: %s", strerror(errno)); }
    safe_close(data->fd, __FILE__, __LINE__);
    free_twd(data);
    return 0;
}

// A pipe to the STDIN of a child that is written to while the child runs, by
// a thread that does not hold the GIL, as the main thread holds it while it
// waits for events. Writing stops, closing the pipe, once it is closed and
// all its data is written, or when the child stops reading it or more than
// max_pending bytes are waiting to be written. {{{
typedef struct {
    int fd;
    pthread_mutex_t lock;
    pthread_cond_t cond;
    // the data waiting to be written
    uint8_t *buf;
    size_t len, capacity, max_pending;
    // closed: no more data is to be written, broken: writing failed
    bool closed, broken;
    // the capsule and the thread
    unsigned refcount;
} StdinStream;

#define STDIN_STREAM_CAPSULE "kitty.StdinStream"

static void
stdin_stream_decref(StdinStream *s) {
    pthread_mutex_lock(&s->lock);
    const bool done = --s->refcount == 0;
    pthread_mutex_unlock(&s->lock);
    if (!done) return;
    pthread_mutex_destroy(&s->lock);
    pthread_cond_destroy(&s->cond);
    free(s->buf);
    free(s);
}

static void *
stdin_stream_thread(void *x) {
    StdinStream *s = x;
    set_thread_name("KittyStdinStrm");
    int flags = fcntl(s->fd, F_GETFL, 0);
    if (flags != -1) fcntl(s->fd, F_SETFL, flags & ~O_NONBLOCK);
    while (true) {
        pthread_mutex_lock(&s->lock);
        while (!s->len && !s->closed) pthread_cond_wait(&s->cond, &s->lock);
        uint8_t *buf = s->buf;
        const size_t sz = s->len;
        s->buf = NULL;
        s->len = 0;
        s->capacity = 0;
        pthread_mutex_unlock(&s->lock);
        if (!sz) break; // closed with all the data written
        size_t pos = 0;
        while (pos < sz) {
            ssize_t n = write(s->fd, buf + pos, sz - pos);
            if (n < 0 && (errno == EINTR || errno == EAGAIN)) continue;
            if (n <= 0) break;
            pos += n;
        }
        free(buf);
        if (pos < sz) {
            // the child closed its STDIN or exited
            pthread_mutex_lock(&s->lock);
            s->broken = true;
            s->closed = true;
            pthread_mutex_unlock(&s->lock);
            break;
        }
    }
    safe_close(s->fd, __FILE__, __LINE__);
    stdin_stream_decref(s);
    return NULL;
}

static void
stdin_stream_close(StdinStream *s) {
    pthread_mutex_lock(&s->lock);
    s->closed = true;
    pthread_cond_signal(&s->cond);
    pthread_mutex_unlock(&s->lock);
}

static void
stdin_stream_capsule_destructor(PyObject *capsule) {
    StdinStream *s = PyCapsule_GetPointer(capsule, STDIN_STREAM_CAPSULE);
    if (!s) return;
    stdin_stream_close(s);
    stdin_stream_decref(s);
}

typedef enum { STDIN_STREAM_OK, STDIN_STREAM_CLOSED, STDIN_STREAM_TOO_MUCH_PENDING, STDIN_STREAM_NO_MEMORY } StdinStreamWriteResult;

// Writing has stopped unless STDIN_STREAM_OK is returned
static StdinStreamWriteResult
stdin_stream_write(StdinStream *s, const uint8_t *data, size_t sz) {
    StdinStreamWriteResult ok = STDIN_STREAM_CLOSED;
    pthread_mutex_lock(&s->lock);
    if (s->closed) goto end;
    if (s->len + sz > s->max_pending) ok = STDIN_STREAM_TOO_MUCH_PENDING;
    else if (s->len + sz > s->capacity) {
        const size_t cap = MAX(s->len + sz, MAX(s->capacity * 2, (size_t)4096));
        uint8_t *buf = realloc(s->buf, cap);
        if (buf) {
            s->buf = buf;
            s->capacity = cap;
        } else ok = STDIN_STREAM_NO_MEMORY;
    }
    if (ok != STDIN_STREAM_CLOSED) {
        // the data written so far is still written
        s->closed = true;
        pthread_cond_signal(&s->cond);
        goto end;
    }
    memcpy(s->buf + s->len, data, sz);
    s->len += sz;
    if (sz) pthread_cond_signal(&s->cond);
    ok = STDIN_STREAM_OK;
end:
    pthread_mutex_unlock(&s->lock);
    return ok;
}

PyObject *
cm_stdin_stream_start(PyObject UNUSED *self, PyObject *args) {
    int fd;
    Py_ssize_t sz, max_pending;
    const char *data;
    if (!PyArg_ParseTuple(args, "iy#n", &fd, &data, &sz, &max_pending)) return NULL;
    StdinStream *s = calloc(1, sizeof(StdinStream));
    if (!s) {
        safe_close(fd, __FILE__, __LINE__);
        return PyErr_NoMemory();
    }
    s->fd = fd;
    s->max_pending = MAX(max_pending, sz);
    s->refcount = 2;
    pthread_mutex_init(&s->lock, NULL);
    pthread_cond_init(&s->cond, NULL);
    if (stdin_stream_write(s, (const uint8_t *)data, sz) == STDIN_STREAM_NO_MEMORY) {
        safe_close(fd, __FILE__, __LINE__);
        s->refcount = 1;
        stdin_stream_decref(s);
        return PyErr_NoMemory();
    }
    PyObject *ans = PyCapsule_New(s, STDIN_STREAM_CAPSULE, stdin_stream_capsule_destructor);
    if (!ans) {
        safe_close(fd, __FILE__, __LINE__);
        s->refcount = 1;
        stdin_stream_decref(s);
        return NULL;
    }
    pthread_t thread;
    int ret = pthread_create(&thread, NULL, stdin_stream_thread, s);
    if (ret != 0) {
        safe_close(fd, __FILE__, __LINE__);
        s->refcount = 1; // freed by the capsule
        s->closed = true;
        Py_DECREF(ans);
        return PyErr_Format(PyExc_OSError, "Failed to start the thread writing to STDIN with error: %s", strerror(ret));
    }
    pthread_detach(thread);
    return ans;
}

PyObject *
cm_stdin_stream_write(PyObject UNUSED *self, PyObject *args) {
    PyObject *capsule;
    Py_ssize_t sz;
    const char *data;
    if (!PyArg_ParseTuple(args, "Oy#", &capsule, &data, &sz)) return NULL;
    StdinStream *s = PyCapsule_GetPointer(capsule, STDIN_STREAM_CAPSULE);
    if (!s) return NULL;
    switch (stdin_stream_write(s, (const uint8_t *)data, sz)) {
        case STDIN_STREAM_OK: Py_RETURN_NONE;
        case STDIN_STREAM_CLOSED: return PyUnicode_FromString("closed");
        case STDIN_STREAM_TOO_MUCH_PENDING: return PyUnicode_FromString("too much pending");
        case STDIN_STREAM_NO_MEMORY: return PyUnicode_FromString("out of memory");
    }
    Py_RETURN_NONE;
}

PyObject *
cm_stdin_stream_close(PyObject UNUSED *self, PyObject *capsule) {
    StdinStream *s = PyCapsule_GetPointer(capsule, STDIN_STREAM_CAPSULE);
    if (!s) return NULL;
    stdin_stream_close(s);
    Py_RETURN_NONE;
}
// }}}

PyObject *
cm_thread_write(PyObject UNUSED *self, PyObject *args) {
    static pthread_t thread;
    int fd;
    Py_ssize_t sz;
    const char *buf;
    if (!PyArg_ParseTuple(args, "is#", &fd, &buf, &sz)) return NULL;
    ThreadWriteData *data = alloc_twd(sz);
    if (data == NULL) return PyErr_NoMemory();
    data->fd = fd;
    memcpy(data->buf, buf, data->sz);
    int ret = pthread_create(&thread, NULL, thread_write, data);
    if (ret != 0) {
        safe_close(fd, __FILE__, __LINE__);
        free_twd(data);
        return PyErr_Format(PyExc_OSError, "Failed to start write thread with error: %s", strerror(ret));
    }
    pthread_detach(thread);
    Py_RETURN_NONE;
}

static void
python_timer_callback(id_type timer_id, void *data) {
    PyObject *callback = (PyObject *)data;
    unsigned long long id = timer_id;
    PyObject *ret = PyObject_CallFunction(callback, "K", id);
    if (ret == NULL) PyErr_Print();
    else Py_DECREF(ret);
    // Timers are dispatched outside the main loop tick, so ensure any state
    // changed by the callback is processed and rendered
    request_tick_callback();
}

static void
python_timer_cleanup(id_type timer_id UNUSED, void *data) {
    if (data) Py_DECREF((PyObject *)data);
}

static PyObject *
add_python_timer(PyObject *self UNUSED, PyObject *args) {
    PyObject *callback;
    double interval;
    int repeats = 1;
    if (!PyArg_ParseTuple(args, "Od|p", &callback, &interval, &repeats)) return NULL;
    // The timer owns a reference to callback, released by python_timer_cleanup
    Py_INCREF(callback);
    unsigned long long timer_id =
        add_main_loop_timer(s_double_to_monotonic_t(interval), repeats ? true : false, python_timer_callback, callback, python_timer_cleanup);
    // On failure the cleanup function is never called, so release the reference here
    if (!timer_id) Py_DECREF(callback);
    return Py_BuildValue("K", timer_id);
}

static PyObject *
remove_python_timer(PyObject *self UNUSED, PyObject *args) {
    unsigned long long timer_id;
    if (!PyArg_ParseTuple(args, "K", &timer_id)) return NULL;
    remove_main_loop_timer(timer_id);
    Py_RETURN_NONE;
}


static void
process_pending_resizes(monotonic_t now) {
    global_state.has_pending_resizes = false;
    for (size_t i = 0; i < global_state.num_os_windows; i++) {
        OSWindow *w = global_state.os_windows + i;
        if (w->live_resize.in_progress) {
            bool update_viewport = false;
            if (w->live_resize.from_os_notification) {
                if (w->live_resize.os_says_resize_complete) update_viewport = true;
                else {
                    // prevent a "hang" if the OS never sends a resize complete event
                    // also reflow the screen when the user pauses resizing so the user can see what the resized
                    // screen will look like.
                    if ((now - w->live_resize.last_resize_event_at) > OPT(resize_debounce_time).on_pause) update_viewport = true;
                    else {
                        global_state.has_pending_resizes = true;
                        set_maximum_wait(s_double_to_monotonic_t(0.05));
                    }
                }
            } else {
                monotonic_t debounce_time = OPT(resize_debounce_time).on_end;
                // if more than one resize event has occurred, wait for a pause
                // before repainting, to avoid rapid transitions between the cells banner
                // and the normal screen
                const monotonic_t since = w->live_resize.num_of_resize_events == 1 ? w->viewport_resized_at : w->live_resize.last_resize_event_at;
                if (now - since >= debounce_time) update_viewport = true;
                else {
                    global_state.has_pending_resizes = true;
                    set_maximum_wait(debounce_time - now + since);
                }
            }
            if (update_viewport) {
                update_os_window_viewport(w, true);
                change_live_resize_state(w, false);
                zero_at_ptr(&w->live_resize);
                // because the window size should be hidden even if update_os_window_viewport does nothing
                // On Wayland some compositors require two redraws after a
                // resize to actually render correctly (Run kitty -1 --wait-for-os-window-close in sway to reproduce)
                w->redraw_count = global_state.is_wayland ? 2 : 1;
            }
        }
    }
}

static void
close_os_window(ChildMonitor *self, OSWindow *os_window) {
    int w = os_window->window_width, h = os_window->window_height;
    int x = 0, y = 0;
    const bool is_fullscreen = is_os_window_fullscreen(os_window);
    // on macOS it can take a while for a new window to become fullscreen
    const bool was_fullscreen = is_fullscreen || is_os_window_fullscreen_pending(os_window);
    if (os_window->handle && !global_state.is_wayland) glfwGetWindowPos(os_window->handle, &x, &y);
    if (is_fullscreen) get_geometry_before_fullscreen(os_window, &x, &y, &w, &h);
    bool is_layer_shell = os_window->is_layer_shell;
    bool was_maximized = false;
    if (os_window->handle && !is_layer_shell) {
        if (os_window->before_fullscreen.is_set && is_fullscreen) {
            was_maximized = os_window->before_fullscreen.was_maximized;
        } else {
            was_maximized = glfwGetWindowAttrib(os_window->handle, GLFW_MAXIMIZED) != 0;
        }
    }
    destroy_os_window(os_window);
    const id_type os_window_id = os_window->id;
#define B(x) ((x) ? Py_True : Py_False)
    call_boss(on_os_window_closed, "KiiiiOOO", os_window_id, x, y, w, h, B(was_maximized), B(was_fullscreen), B(is_layer_shell));
#undef B
    // Python code, such as watchers run when windows are closed, can create OS
    // windows, re-allocating the array of OS windows
    if (!(os_window = os_window_for_id(os_window_id))) return;
    for (size_t t = 0; t < os_window->num_tabs; t++) {
        Tab *tab = os_window->tabs + t;
        for (size_t w = 0; w < tab->num_windows; w++) mark_child_for_close(self, tab->windows[w].id);
    }
    remove_os_window(os_window->id);
}

static bool
process_pending_closes(ChildMonitor *self) {
    if (global_state.quit_request == CONFIRMABLE_CLOSE_REQUESTED) { call_boss(quit, ""); }
    if (global_state.quit_request == IMPERATIVE_CLOSE_REQUESTED) {
        for (size_t w = 0; w < global_state.num_os_windows; w++) global_state.os_windows[w].close_request = IMPERATIVE_CLOSE_REQUESTED;
    }
    bool has_open_windows = false;
    for (size_t w = global_state.num_os_windows; w > 0; w--) {
        OSWindow *os_window = global_state.os_windows + w - 1;
        switch (os_window->close_request) {
            case NO_CLOSE_REQUESTED: has_open_windows = true; break;
            case CONFIRMABLE_CLOSE_REQUESTED:
                os_window->close_request = CLOSE_BEING_CONFIRMED;
                call_boss(confirm_os_window_close, "K", os_window->id);
                // Python code can create OS windows, re-allocating the array of OS windows
                os_window = global_state.os_windows + w - 1;
                if (os_window->close_request == IMPERATIVE_CLOSE_REQUESTED) {
                    close_os_window(self, os_window);
                } else has_open_windows = true;
                break;
            case CLOSE_BEING_CONFIRMED: has_open_windows = true; break;
            case IMPERATIVE_CLOSE_REQUESTED: close_os_window(self, os_window); break;
        }
    }
    global_state.has_pending_closes = false;
    // Python code run while closing, such as watchers, can create new OS
    // windows, which the loop above does not visit
    if (global_state.quit_request != IMPERATIVE_CLOSE_REQUESTED) {
        for (size_t w = 0; w < global_state.num_os_windows; w++) {
            if (global_state.os_windows[w].close_request != IMPERATIVE_CLOSE_REQUESTED) has_open_windows = true;
        }
    }
#ifdef __APPLE__
    if (!OPT(macos_quit_when_last_window_closed)) {
        if (!has_open_windows && global_state.quit_request != IMPERATIVE_CLOSE_REQUESTED) has_open_windows = true;
    }
#endif
    return !has_open_windows;
}

#ifdef __APPLE__
// If we create new OS windows during wait_events(), using global menu actions
// via the mouse causes a crash because of the way autorelease pools work in
// glfw/cocoa. So we use a flag instead.
static bool cocoa_pending_actions[NUM_COCOA_PENDING_ACTIONS] = {0};
static bool has_cocoa_pending_actions = false;
typedef struct cocoa_list {
    char **items;
    size_t count, capacity;
} cocoa_list;
typedef struct {
    char *wd;
    cocoa_list open_urls, untracked_notifications;
} CocoaPendingActionsData;
static CocoaPendingActionsData cocoa_pending_actions_data = {0};

static void
cocoa_append_to_pending_list(cocoa_list *array, const char *item) {
    ensure_space_for(array, items, char *, array->count + 1, capacity, 8, false);
    array->items[array->count++] = strdup(item);
}

static void
cocoa_free_pending_list(cocoa_list *array) {
    for (size_t i = 0; i < array->count; i++) free(array->items[i]);
    free(array->items);
    zero_at_ptr(array);
}

static void
cocoa_free_actions_data(void) {
    if (cocoa_pending_actions_data.wd) {
        free(cocoa_pending_actions_data.wd);
        cocoa_pending_actions_data.wd = NULL;
    }
    cocoa_free_pending_list(&cocoa_pending_actions_data.open_urls);
    cocoa_free_pending_list(&cocoa_pending_actions_data.untracked_notifications);
}

void
set_cocoa_pending_action(CocoaPendingAction action, const char *data) {
    if (data) {
        switch (action) {
            case LAUNCH_URLS: cocoa_append_to_pending_list(&cocoa_pending_actions_data.open_urls, data); break;
            case COCOA_NOTIFICATION_UNTRACKED: cocoa_append_to_pending_list(&cocoa_pending_actions_data.untracked_notifications, data); break;
            default:
                if (cocoa_pending_actions_data.wd) free(cocoa_pending_actions_data.wd);
                cocoa_pending_actions_data.wd = strdup(data);
                break;
        }
    }
    cocoa_pending_actions[action] = true;
    has_cocoa_pending_actions = true;
    // The main loop may be blocking on the event queue, if e.g. unfocused.
    // Unjam it so the pending action is processed right now.
    wakeup_main_loop();
}

bool
is_cocoa_action_blocked_by_modal_popup(CocoaPendingAction action) {
    // The menu actions that act on the focused OS window, or the windows in
    // it, are not done while it has a modal popup, which gets all input.
    // CLOSE_OS_WINDOW and QUIT are not blocked, Boss.confirm_os_window_close()
    // and Boss.quit() decide if they can be done. USER_MENU_ACTION is not
    // blocked, Boss.user_menu_action() allows the actions that act on the popup.
    // The menu items for the blocked actions are disabled, see validateMenuItem
    // in cocoa_window.m.
    switch (action) {
        case PREFERENCES_WINDOW:
        case NEW_TAB_WITH_WD:
        case CLOSE_TAB:
        case NEW_TAB:
        case NEXT_TAB:
        case PREVIOUS_TAB:
        case DETACH_TAB:
        case NEW_WINDOW:
        case CLOSE_WINDOW:
        case RESET_TERMINAL:
        case CLEAR_TERMINAL_AND_SCROLLBACK:
        case CLEAR_SCROLLBACK:
        case CLEAR_SCREEN:
        case CLEAR_LAST_COMMAND:
        case SEARCH_SCROLLBACK: return true;
        default: return false;
    }
}

static void
block_cocoa_actions_for_modal_popup(void) {
    // Catches the blocked actions triggered while their menu items were not
    // yet disabled, such as when the popup appeared with the menu open
    const id_type modal_id = focused_os_window_modal_id();
    if (!modal_id) return;
    bool was_blocked = false;
    for (int i = 0; i < NUM_COCOA_PENDING_ACTIONS; i++) {
        if (cocoa_pending_actions[i] && is_cocoa_action_blocked_by_modal_popup((CocoaPendingAction)i)) {
            cocoa_pending_actions[i] = false;
            was_blocked = true;
        }
    }
    if (was_blocked) call_boss(modal_input_blocked, "K", modal_id);
}

static void
process_cocoa_pending_actions(void) {
    block_cocoa_actions_for_modal_popup();
    if (cocoa_pending_actions[PREFERENCES_WINDOW]) { call_boss(edit_config_file, NULL); }
    if (cocoa_pending_actions[APPLICATION_REOPEN]) { call_boss(application_reopen, NULL); }
    if (cocoa_pending_actions[NEW_OS_WINDOW]) { call_boss(new_os_window, NULL); }
    if (cocoa_pending_actions[CLOSE_OS_WINDOW]) { call_boss(close_os_window, NULL); }
    if (cocoa_pending_actions[CLOSE_TAB]) { call_boss(close_tab, NULL); }
    if (cocoa_pending_actions[NEW_TAB]) { call_boss(new_tab, NULL); }
    if (cocoa_pending_actions[NEXT_TAB]) { call_boss(next_tab, NULL); }
    if (cocoa_pending_actions[PREVIOUS_TAB]) { call_boss(previous_tab, NULL); }
    if (cocoa_pending_actions[DETACH_TAB]) { call_boss(detach_tab, NULL); }
    if (cocoa_pending_actions[NEW_WINDOW]) { call_boss(new_window, NULL); }
    if (cocoa_pending_actions[CLOSE_WINDOW]) { call_boss(close_window, NULL); }
    if (cocoa_pending_actions[RESET_TERMINAL]) { call_boss(clear_terminal, "sO", "reset", Py_True); }
    if (cocoa_pending_actions[CLEAR_TERMINAL_AND_SCROLLBACK]) { call_boss(clear_terminal, "sO", "to_cursor", Py_True); }
    if (cocoa_pending_actions[CLEAR_SCROLLBACK]) { call_boss(clear_terminal, "sO", "scrollback", Py_True); }
    if (cocoa_pending_actions[CLEAR_SCREEN]) { call_boss(clear_terminal, "sO", "to_cursor_scroll", Py_True); }
    if (cocoa_pending_actions[CLEAR_LAST_COMMAND]) { call_boss(clear_terminal, "sO", "last_command", Py_True); }
    if (cocoa_pending_actions[RELOAD_CONFIG]) { call_boss(load_config_file, NULL); }
    if (cocoa_pending_actions[TOGGLE_MACOS_SECURE_KEYBOARD_ENTRY]) { call_boss(toggle_macos_secure_keyboard_entry, NULL); }
    if (cocoa_pending_actions[MACOS_CYCLE_THROUGH_OS_WINDOWS]) { call_boss(macos_cycle_through_os_windows, NULL); }
    if (cocoa_pending_actions[MACOS_CYCLE_THROUGH_OS_WINDOWS_BACKWARDS]) { call_boss(macos_cycle_through_os_windows_backwards, NULL); }
    if (cocoa_pending_actions[SEARCH_SCROLLBACK]) { call_boss(search_scrollback_in_active, NULL); }
    if (cocoa_pending_actions[TOGGLE_FULLSCREEN]) { call_boss(toggle_fullscreen, NULL); }
    if (cocoa_pending_actions[OPEN_KITTY_WEBSITE]) { call_boss(open_kitty_website, NULL); }
    if (cocoa_pending_actions[HIDE]) { call_boss(hide_macos_app, NULL); }
    if (cocoa_pending_actions[HIDE_OTHERS]) { call_boss(hide_macos_other_apps, NULL); }
    if (cocoa_pending_actions[MINIMIZE]) { call_boss(minimize_macos_window, NULL); }
    if (cocoa_pending_actions[QUIT]) { call_boss(quit, NULL); }
    if (cocoa_pending_actions[PASTE_FROM_CLIPBOARD]) { call_boss(paste_from_clipboard, NULL); }
    if (cocoa_pending_actions[COPY_OR_NOOP]) { call_boss(copy_or_noop, NULL); }
    if (cocoa_pending_actions_data.wd) {
        if (cocoa_pending_actions[NEW_OS_WINDOW_WITH_WD]) { call_boss(new_os_window_with_wd, "sO", cocoa_pending_actions_data.wd, Py_True); }
        if (cocoa_pending_actions[NEW_TAB_WITH_WD]) { call_boss(new_tab_with_wd, "sO", cocoa_pending_actions_data.wd, Py_True); }
        if (cocoa_pending_actions[USER_MENU_ACTION]) { call_boss(user_menu_action, "s", cocoa_pending_actions_data.wd); }
        free(cocoa_pending_actions_data.wd);
        cocoa_pending_actions_data.wd = NULL;
    }
    for (unsigned cpa = 0; cpa < cocoa_pending_actions_data.open_urls.count; cpa++) {
        if (cocoa_pending_actions_data.open_urls.items[cpa]) {
            call_boss(launch_urls, "s", cocoa_pending_actions_data.open_urls.items[cpa]);
            free(cocoa_pending_actions_data.open_urls.items[cpa]);
            cocoa_pending_actions_data.open_urls.items[cpa] = NULL;
        }
    }
    cocoa_pending_actions_data.open_urls.count = 0;

    for (unsigned cpa = 0; cpa < cocoa_pending_actions_data.untracked_notifications.count; cpa++) {
        if (cocoa_pending_actions_data.untracked_notifications.items[cpa]) {
            cocoa_report_live_notifications(cocoa_pending_actions_data.untracked_notifications.items[cpa]);
            free(cocoa_pending_actions_data.untracked_notifications.items[cpa]);
            cocoa_pending_actions_data.untracked_notifications.items[cpa] = NULL;
        }
    }
    cocoa_pending_actions_data.untracked_notifications.count = 0;


    memset(cocoa_pending_actions, 0, sizeof(cocoa_pending_actions));
    has_cocoa_pending_actions = false;
}
#endif

static void process_global_state(void *data);

static void
do_state_check(id_type timer_id UNUSED, void *data) {
    EVDBG("State check timer fired");
    process_global_state(data);
}

static id_type state_check_timer = 0;

static void
process_global_state(void *data) {
    EVDBG("Processing global state");
    ChildMonitor *self = data;
    maximum_wait = -1;
    bool state_check_timer_enabled = false;

    monotonic_t now = monotonic();
    if (global_state.has_pending_resizes) process_pending_resizes(now);
    global_state.parsing_input = true;
    parse_input(self);
    global_state.parsing_input = false;
    render(now);
#ifdef __APPLE__
    if (has_cocoa_pending_actions) {
        process_cocoa_pending_actions();
        maximum_wait = 0; // ensure loop ticks again so that the actions side effects are performed immediately
    }
#endif
    report_reaped_pids();
    bool should_quit = false;
    if (global_state.has_pending_closes) should_quit = process_pending_closes(self);
    if (should_quit) {
        stop_main_loop();
    } else {
        if (maximum_wait >= 0) {
            if (maximum_wait == 0) request_tick_callback();
            else state_check_timer_enabled = true;
        }
    }
    update_main_loop_timer(state_check_timer, MAX(0, maximum_wait), state_check_timer_enabled);
}

static PyObject *
main_loop(ChildMonitor *self, PyObject *a UNUSED) {
#define main_loop_doc "The main thread loop"
    state_check_timer = add_main_loop_timer(1000, true, do_state_check, self, NULL);
    run_main_loop(process_global_state, self);
#ifdef __APPLE__
    cocoa_free_actions_data();
#endif
    if (PyErr_Occurred()) return NULL;
    Py_RETURN_NONE;
}

// }}}

// I/O thread functions {{{

static void
add_children(ChildMonitor *self) {
    for (; add_queue_count > 0 && self->count < MAX_CHILDREN;) {
        add_queue_count--;
        children[self->count] = add_queue[add_queue_count];
        add_queue[add_queue_count] = EMPTY_CHILD;
        children_fds[EXTRA_FDS + self->count].fd = children[self->count].fd;
        children_fds[EXTRA_FDS + self->count].events = POLLIN;
        self->count++;
    }
}


static void
hangup(pid_t pid) {
    errno = 0;
    pid_t pgid = getpgid(pid);
    if (errno == ESRCH) return;
    if (errno != 0) {
        perror("Failed to get process group id for child");
        return;
    }
    if (killpg(pgid, SIGHUP) != 0) {
        if (errno != ESRCH) perror("Failed to kill child");
    }
}


static void
cleanup_child(ssize_t i) {
    safe_close(children[i].fd, __FILE__, __LINE__);
    if (children[i].pid > 0) hangup(children[i].pid);
}


static size_t
remove_children(ChildMonitor *self) {
    // Returns the number of removed children that the main thread must be woken for, which is
    // all but those it closed itself, for which the SIGCHLD from the hangup wakes it.
    size_t needs_wake = 0;
    if (self->count > 0) {
        size_t count = 0;
        for (ssize_t i = self->count - 1; i >= 0; i--) {
            if (children[i].needs_removal) {
                count++;
                if (!children[i].close_requested || children[i].pid <= 0) needs_wake++;
                cleanup_child(i);
                remove_queue[remove_queue_count] = children[i];
                remove_queue_count++;
                children[i] = EMPTY_CHILD;
                children_fds[EXTRA_FDS + i].fd = -1;
                size_t num_to_right = self->count - 1 - i;
                if (num_to_right > 0) {
                    memmove(children + i, children + i + 1, num_to_right * sizeof(Child));
                    memmove(children_fds + EXTRA_FDS + i, children_fds + EXTRA_FDS + i + 1, num_to_right * sizeof(struct pollfd));
                }
            }
        }
        self->count -= count;
    }
    return needs_wake;
}


#ifdef __APPLE__
// The macOS pty driver hands out data in chunks of at most 1024 bytes, so with
// a single read per poll() a child producing bulk output costs us a poll() and
// a wakeup of the I/O thread per kilobyte. Instead, when a read returns a full
// chunk, which means the child might have more data for us, keep reading until it runs
// out or PTY_GATHER_MAX bytes have been read. Each read is handed to the parser
// as soon as it completes, so the parser thread runs in parallel with the
// gathering and interactive latency is unchanged. The cap keeps a single busy
// child from monopolising the I/O thread, and must be small enough that the
// main loop is still woken often enough to keep the parser fed.
#define PTY_READ_CHUNK 1024u
#define PTY_GATHER_MAX (64u * 1024u)
#define pty_has_more_data(total, len) ((total) < PTY_GATHER_MAX && (size_t)(len) >= PTY_READ_CHUNK)
#else
// Other platforms return more data in a single read() so this is unlikely to help and may harm instead.
#define pty_has_more_data(total, len) (false)
#endif

static bool
read_bytes(int fd, Screen *screen, size_t *bytes_read) {
    size_t total = 0;
    bool child_alive = true, read_more = true;

    while (read_more) {
        size_t available_buffer_space;
        uint8_t *buf = vt_parser_create_write_buffer(screen->vt_parser, &available_buffer_space);
        if (!available_buffer_space) break;
        ssize_t len;
        while ((len = read(fd, buf, available_buffer_space)) < 0) {
            if (errno == EINTR) continue;
            // poll() told us data was ready, so wait for it, but only before anything has been read
            if (errno == EAGAIN && !total) continue;
            // ECONNRESET is the daemon of a domain having gone away without reading everything we sent it
            if (errno != EAGAIN && errno != EIO && errno != ECONNRESET) perror("Call to read() from child fd failed");
            if (errno != EAGAIN) child_alive = false;
            break;
        }
        if (len > 0) {
            total += len;
            // a short read means the child has no more data queued for us
            read_more = pty_has_more_data(total, len);
        } else {
            if (len == 0) child_alive = false; // EOF
            len = 0;                           // the write buffer must be committed even when nothing was read
            read_more = false;
        }
        vt_parser_commit_write(screen->vt_parser, len);
    }
    *bytes_read += total;
    return child_alive;
}


typedef struct {
    bool kill_signal, child_died, reload_config;
} SignalSet;

static bool
handle_signal(const siginfo_t *siginfo, void *data) {
    SignalSet *ss = data;
    switch (siginfo->si_signo) {
        case SIGINT:
        case SIGTERM:
        case SIGHUP: ss->kill_signal = true; break;
        case SIGCHLD: ss->child_died = true; break;
        case SIGUSR1: ss->reload_config = true; break;
        case SIGUSR2: log_error("Received SIGUSR2: %d\n", siginfo->si_value.sival_int); break;
        default: break;
    }
    return true;
}

static void
mark_child_for_removal(ChildMonitor *self, pid_t pid, int exit_status) {
    children_mutex(lock);
    for (size_t i = 0; i < self->count; i++) {
        if (children[i].pid == pid) {
            children[i].needs_removal = true;
            children[i].exit_status = exit_status;
            children[i].child_died = true;
            break;
        }
    }
    children_mutex(unlock);
}

static void
mark_monitored_pids(pid_t pid, int status) {
    bool is_monitored = false;
    children_mutex(lock);
    for (ssize_t i = monitored_pids_count - 1; i >= 0; i--) {
        if (pid == monitored_pids[i]) {
            is_monitored = true;
            add_reaped_pid(pid, status);
            remove_i_from_array(monitored_pids, (size_t)i, monitored_pids_count);
        }
    }
    if (!is_monitored) {
        unmonitored_pids[unmonitored_pids_pos].status = status;
        unmonitored_pids[unmonitored_pids_pos].pid = pid;
        unmonitored_pids_pos = (unmonitored_pids_pos + 1) % arraysz(unmonitored_pids);
    }
    children_mutex(unlock);
}

static void
reap_children(ChildMonitor *self, bool enable_close_on_child_death) {
    int status;
    pid_t pid;
    (void)self;
    while (true) {
        pid = waitpid(-1, &status, WNOHANG);
        if (pid == -1) {
            if (errno != EINTR) break;
        } else if (pid > 0) {
            if (enable_close_on_child_death) mark_child_for_removal(self, pid, status);
            mark_monitored_pids(pid, status);
        } else break;
    }
}

#ifdef KITTY_PRINT_BYTES_SENT_TO_CHILD
static void
print_text(const unsigned char *text, ssize_t sz) {
    for (ssize_t i = 0; i < sz; i++) {
        unsigned char ch = text[i];
        if (32 <= ch && ch < 127) {
            if (ch == '\\') fprintf(stderr, "%c", ch);
            fprintf(stderr, "%c", ch);
        } else fprintf(stderr, "\\x%02x", ch);
    }
}
#endif


// Returns true if everything queued for the child was written. Must be called with the write mutex held.
static bool
write_to_child(Child *child) {
    ssize_t ret = 0;
    const int fd = child->fd;
    Screen *screen = child->screen;
    // Before writing as the reaction can arrive before write() returns
    child->reaction_expected = true;
    while (screen->write_buf_start < screen->write_buf_used) {
        ret = write(fd, screen->write_buf + screen->write_buf_start, screen->write_buf_used - screen->write_buf_start);
#ifdef KITTY_PRINT_BYTES_SENT_TO_CHILD
        fprintf(stderr, "Wrote: %zd bytes: ", ret);
#endif
        if (ret > 0) {
#ifdef KITTY_PRINT_BYTES_SENT_TO_CHILD
            print_text(screen->write_buf + screen->write_buf_start, ret);
#endif
            screen->write_buf_start += ret;
        } else if (ret == 0) {
            // could mean anything, ignore
            break;
        } else {
            if (errno == EINTR) continue;
            if (errno == EWOULDBLOCK || errno == EAGAIN) break;
            // EPIPE is the daemon of a domain having closed its end, which is noticed when reading
            if (errno != EPIPE) perror("Call to write() to child fd failed, discarding data.");
            screen->write_buf_start = screen->write_buf_used;
        }
#ifdef KITTY_PRINT_BYTES_SENT_TO_CHILD
        fprintf(stderr, "\n");
#endif
    }
    const size_t pending = screen->write_buf_used - screen->write_buf_start;
    if (!pending) {
        screen->write_buf_start = screen->write_buf_used = screen->write_buf_unlimited_end = 0;
        // free the memory used by large replies and pastes
        if (screen->write_buf_sz > BUFSIZ) {
            screen->write_buf_sz = BUFSIZ;
            screen->write_buf = PyMem_RawRealloc(screen->write_buf, screen->write_buf_sz);
            if (screen->write_buf == NULL) { fatal("Out of memory."); }
        }
    }
    // compact lazily to keep large pastes linear
    else if (screen->write_buf_start > pending)
        compact_write_buf(screen);
    if (pending) child->reaction_expected = false;
    return !pending;
}

// Input that arrives within INPUT_WAKEUP_MIN_INTERVAL of the last wakeup for input
// waits for the interval to pass, unless INPUT_WAKEUP_MIN_BYTES have been read. This
// bounds the wakeup rate when the parser consumes input faster than it arrives, such
// as for the payload of long escape codes, where the pty hands us a KB or two per
// wait and the main loop would otherwise be woken for every one of them.
#define INPUT_WAKEUP_MIN_INTERVAL (250 * MONOTONIC_T_1e3)
#define INPUT_WAKEUP_MIN_BYTES (64u * 1024u)

// poll() on children_fds with a timeout in nanoseconds, negative for no timeout, as
// poll() itself has only millisecond resolution, which is too coarse for
// INPUT_WAKEUP_MIN_INTERVAL.
#ifdef __APPLE__
static int io_kqueue = -1;

static int
poll_children_fds(nfds_t nfds, monotonic_t timeout) {
    // Every call specifies the complete interest set, with unwanted filters disabled
    // rather than deleted, so that the changes and the wait are a single syscall and
    // no registration state needs to be tracked. Closing an fd removes its filters.
    static struct kevent changes[2 * (MAX_CHILDREN + EXTRA_FDS)], events[2 * (MAX_CHILDREN + EXTRA_FDS)];
    if (io_kqueue < 0 && (io_kqueue = kqueue()) < 0) return -1;
    int nchanges = 0;
    for (nfds_t i = 0; i < nfds; i++) {
        struct pollfd *p = children_fds + i;
        p->revents = 0;
        if (p->fd < 0) continue;
        EV_SET(changes + nchanges++, p->fd, EVFILT_READ, EV_ADD | (p->events & POLLIN ? EV_ENABLE : EV_DISABLE), 0, 0, (void *)(uintptr_t)i);
        EV_SET(changes + nchanges++, p->fd, EVFILT_WRITE, EV_ADD | (p->events & POLLOUT ? EV_ENABLE : EV_DISABLE), 0, 0, (void *)(uintptr_t)i);
    }
    struct timespec ts = {.tv_sec = timeout / MONOTONIC_T_1e9, .tv_nsec = timeout % MONOTONIC_T_1e9};
    // The event list must have room for an error for every change, as otherwise
    // kevent() fails outright when a change fails, such as for a closed fd
    int n = kevent(io_kqueue, changes, nchanges, events, nchanges, timeout < 0 ? NULL : &ts);
    if (n <= 0) return n;
    int ans = 0;
    for (int k = 0; k < n; k++) {
        const struct kevent *e = events + k;
        struct pollfd *p = children_fds + (uintptr_t)e->udata;
        const short before = p->revents;
        if (e->flags & EV_ERROR) p->revents |= e->data == EBADF ? POLLNVAL : POLLERR;
        else {
            p->revents |= e->filter == EVFILT_READ ? POLLIN : POLLOUT;
            if (e->flags & EV_EOF) p->revents |= POLLHUP;
        }
        if (!before && p->revents) ans++;
    }
    return ans;
}

static void
cleanup_poll_children_fds(void) {
    if (io_kqueue > -1) safe_close(io_kqueue, __FILE__, __LINE__);
    io_kqueue = -1;
}
#else
#ifdef __NetBSD__
#define ppoll pollts
#endif

static int
poll_children_fds(nfds_t nfds, monotonic_t timeout) {
    struct timespec ts = {.tv_sec = timeout / MONOTONIC_T_1e9, .tv_nsec = timeout % MONOTONIC_T_1e9};
    return ppoll(children_fds, nfds, timeout < 0 ? NULL : &ts, NULL);
}

static void
cleanup_poll_children_fds(void) {}
#endif

static void *
io_loop(void *data) {
    // The I/O thread loop
    size_t i;
    int ret;
    bool has_more, child_data_received, wake_needed, input_wakeup_deferred = false;
    size_t bytes_since_input_wakeup = 0;
    monotonic_t last_input_wakeup_at = 0, now;
    Screen *screen;
    ChildMonitor *self = (ChildMonitor *)data;
    set_thread_name("KittyChildMon");

    while (LIKELY(!self->shutting_down)) {
        children_mutex(lock);
        // Add first, as a child can be closed while it is still in the add queue
        add_children(self);
        // The main thread flush-parses the remove queue
        wake_needed = remove_children(self) > 0;
        children_mutex(unlock);
        child_data_received = false;
        for (i = 0; i < self->count + EXTRA_FDS; i++) children_fds[i].revents = 0;
        for (i = 0; i < self->count; i++) {
            screen = children[i].screen;
            /* printf("i:%lu id:%lu fd: %d read_buf_sz: %lu write_buf_used: %lu\n", i, children[i].id, children[i].fd, screen->read_buf_sz,
             * screen->write_buf_used); */
            children_fds[EXTRA_FDS + i].events = vt_parser_has_space_for_input(screen->vt_parser) ? POLLIN : 0;
            screen_mutex(lock, write);
            children_fds[EXTRA_FDS + i].events |= (screen->write_buf_used ? POLLOUT : 0);
            screen_mutex(unlock, write);
        }
        // A removed child needs the main loop now, as it is no longer polled
        if (wake_needed) ret = 0;
        else {
            monotonic_t timeout = -1;
            if (input_wakeup_deferred) timeout = MAX(0, last_input_wakeup_at + INPUT_WAKEUP_MIN_INTERVAL - monotonic());
            ret = poll_children_fds(self->count + EXTRA_FDS, timeout);
        }
        if (ret > 0) {
            if (children_fds[0].revents & POLLIN) drain_fd(children_fds[0].fd); // wakeup
            if (children_fds[1].revents & POLLIN) {
                SignalSet ss = {0};
                wake_needed = true;
                read_signals(children_fds[1].fd, handle_signal, &ss);
                if (ss.kill_signal || ss.reload_config) {
                    children_mutex(lock);
                    if (ss.kill_signal) kill_signal_received = true;
                    if (ss.reload_config) reload_config_signal_received = true;
                    children_mutex(unlock);
                }
                if (ss.child_died) reap_children(self, OPT(close_on_child_death));
            }
            for (i = 0; i < self->count; i++) {
                if (children_fds[EXTRA_FDS + i].revents & (POLLIN | POLLHUP)) {
                    child_data_received = true;
                    if (children[i].reaction_expected) {
                        // Such as the echo of a key press or the next query of a program so parse it without delay
                        children[i].reaction_expected = false;
                        last_input_wakeup_at = 0;
                    }
                    has_more = read_bytes(children_fds[EXTRA_FDS + i].fd, children[i].screen, &bytes_since_input_wakeup);
                    if (!has_more) {
                        // child is dead. The next iteration queues it and wakes the main thread.
                        children_mutex(lock);
                        children[i].needs_removal = true;
                        children_mutex(unlock);
                    }
                }
                if (children_fds[EXTRA_FDS + i].revents & POLLOUT) {
                    screen = children[i].screen;
                    screen_mutex(lock, write);
                    write_to_child(children + i);
                    screen_mutex(unlock, write);
                }
                if (children_fds[EXTRA_FDS + i].revents & POLLNVAL) {
                    // fd was closed
                    children_mutex(lock);
                    children[i].needs_removal = true;
                    children_mutex(unlock);
                    log_error("The child %lu had its fd unexpectedly closed", children[i].id);
                }
            }
#ifdef DEBUG_POLL_EVENTS
            for (i = 0; i < self->count + EXTRA_FDS; i++) {
#define P(w) \
    if (children_fds[i].revents & w) printf("i:%lu %s\n", i, #w);
                P(POLLIN);
                P(POLLPRI);
                P(POLLOUT);
                P(POLLERR);
                P(POLLHUP);
                P(POLLNVAL);
#undef P
            }
#endif
        } else if (ret < 0) {
            if (errno != EAGAIN && errno != EINTR) { perror("Call to poll() failed"); }
        }
        // Waking the main loop is expensive on some platforms, such as cocoa, so it is
        // woken only if it is not already due to parse, which coalesces the wakeups of a
        // continuous stream of output into one per parse, and at most once per
        // INPUT_WAKEUP_MIN_INTERVAL unless enough input has accumulated.
        if (child_data_received || input_wakeup_deferred) {
            input_wakeup_deferred = false;
            // The parse the main loop was already woken for consumes this input
            if (atomic_load(&input_wakeup_pending)) bytes_since_input_wakeup = 0;
            else {
                now = monotonic();
                if (bytes_since_input_wakeup >= INPUT_WAKEUP_MIN_BYTES || now - last_input_wakeup_at >= INPUT_WAKEUP_MIN_INTERVAL) {
                    if (!atomic_exchange(&input_wakeup_pending, true)) wake_needed = true;
                    last_input_wakeup_at = now;
                    bytes_since_input_wakeup = 0;
                } else input_wakeup_deferred = true;
            }
        }
        if (wake_needed) wakeup_main_thread(self);
    }
    children_mutex(lock);
    for (i = 0; i < self->count; i++) children[i].needs_removal = true;
    remove_children(self);
    children_mutex(unlock);
    cleanup_poll_children_fds();
    return 0;
}
// }}}

// {{{ Talk thread functions

typedef struct {
    int fd;
    size_t offset; // in the data waiting to be written
} FdToSend;

typedef struct {
    id_type id;
    size_t num_of_unresponded_messages_sent_to_main_thread, fd_array_idx;
    bool finished_reading, waiting_for_async_response;
    int fd;
    struct {
        char *data;
        size_t capacity, used, command_end;
        bool finished;
    } read;
    struct {
        char *data;
        size_t capacity, used;
        bool failed;
    } write;
    struct {
        FdToSend *items;
        size_t capacity, count;
    } fds_to_send;
    PeerType type;
    bool close_requested; // only for domain peers
} Peer;
static id_type peer_id_counter = 0;

typedef struct {
    size_t num_peers, peers_capacity;
    Peer *peers;
    LoopData loop_data;
} TalkData;
static TalkData talk_data = {0};

static int
start_talk_thread(ChildMonitor *self) {
    if (talk_thread_started) return 0;
    if (!init_loop_data(&talk_data.loop_data, 0)) return errno;
    int ret = pthread_create(&self->talk_thread, NULL, talk_loop, self);
    talk_thread_started = ret == 0;
    return ret;
}

typedef struct pollfd PollFD;
#define PEER_LIMIT 256
#define nuke_socket(s)                     \
    {                                      \
        shutdown(s, SHUT_RDWR);            \
        safe_close(s, __FILE__, __LINE__); \
    }

static id_type
add_peer(int peer, PeerType type) {
    id_type ans = 0;
    if (talk_data.num_peers < PEER_LIMIT) {
        ensure_space_for(&talk_data, peers, Peer, talk_data.num_peers + 8, peers_capacity, 8, false);
        Peer *p = talk_data.peers + talk_data.num_peers++;
        memset(p, 0, sizeof(Peer));
        p->fd = peer;
        // MSG_DONTWAIT still blocks on macOS
        int flags = fcntl(peer, F_GETFL);
        if (flags != -1) fcntl(peer, F_SETFL, flags | O_NONBLOCK);
        p->id = ++peer_id_counter;
        if (!p->id) p->id = ++peer_id_counter;
        ans = p->id;
        p->type = type;
    } else {
        log_error("Too many peers want to talk, ignoring one.");
        nuke_socket(peer);
    }
    return ans;
}

static atomic_int injected_accept_failures = 0; // testing only
static bool accept_error_logged = false;

static PyObject *
fail_next_accepts(PyObject *s UNUSED, PyObject *a) {
#define fail_next_accepts_doc "fail_next_accepts(n) -> make the next n talk thread accepts fail for testing"
    long n = PyLong_AsLong(a);
    if (n == -1 && PyErr_Occurred()) return NULL;
    if (n > INT_MAX) n = INT_MAX;
    const int prev = n >= 0 ? atomic_exchange(&injected_accept_failures, (int)n) : atomic_load(&injected_accept_failures);
    return PyLong_FromLong(prev);
}

static bool
accept_peer(int listen_fd, bool shutting_down, bool is_remote_control_peer, bool verify_peer_uid) {
    int peer = -1, err = 0;
    int injected = atomic_load_explicit(&injected_accept_failures, memory_order_relaxed);
    while (UNLIKELY(injected > 0) && !atomic_compare_exchange_weak(&injected_accept_failures, &injected, injected - 1));
    if (UNLIKELY(injected > 0)) err = EMFILE;
    if (!err) {
        peer = accept(listen_fd, NULL, NULL);
        if (peer == -1) err = errno;
    }
    if (UNLIKELY(peer == -1)) {
        if (err == EINTR) return true;
        if (shutting_down || err == EBADF || err == EINVAL || err == ENOTSOCK) return false;
        if (!accept_error_logged) log_error("accept() on talk socket failed with error: %s", strerror(err));
        accept_error_logged = true;
        if (err != ECONNABORTED && err != EAGAIN && err != EWOULDBLOCK) {
            // the pending connection was not consumed, avoid spinning on a readable listener
            struct timespec ts = {.tv_nsec = 50 * 1000000};
            nanosleep(&ts, NULL);
        }
        return true;
    }
    accept_error_logged = false;
    if (verify_peer_uid) {
        uid_t peer_uid;
        gid_t peer_gid;
        if (!get_peer_credentials(peer, &peer_uid, &peer_gid)) {
            log_error("Denying access to peer because failed to get uid and gid for peer: %d with error: %s", peer, strerror(errno));
            shutdown(peer, SHUT_RDWR);
            safe_close(peer, __FILE__, __LINE__);
            return true;
        }
        if (peer_uid != geteuid()) {
            log_error("Denying access to peer because its uid (%d) does not match our uid (%d)", peer_uid, geteuid());
            shutdown(peer, SHUT_RDWR);
            safe_close(peer, __FILE__, __LINE__);
            return true;
        }
    }
    talk_mutex(lock);
    add_peer(peer, is_remote_control_peer ? REMOTE_CONTROL_PEER : SINGLE_INSTANCE_PEER);
    talk_mutex(unlock);
    return true;
}

static void
discard_pending_writes(Peer *peer) {
    peer->write.used = 0;
    for (size_t i = 0; i < peer->fds_to_send.count; i++) safe_close(peer->fds_to_send.items[i].fd, __FILE__, __LINE__);
    peer->fds_to_send.count = 0;
}

static void
free_peer(Peer *peer) {
    discard_pending_writes(peer);
    free(peer->fds_to_send.items);
    peer->fds_to_send.items = NULL;
    free(peer->read.data);
    peer->read.data = NULL;
    free(peer->write.data);
    peer->write.data = NULL;
    if (peer->fd > -1) {
        nuke_socket(peer->fd);
        peer->fd = -1;
    }
}

#define KITTY_CMD_PREFIX "\x1bP@kitty-cmd{"

static void
queue_peer_message(ChildMonitor *self, Peer *peer) {
    talk_mutex(lock);
    ensure_space_for(self, messages, Message, self->messages_count + 16, messages_capacity, 16, true);
    Message *m = self->messages + self->messages_count++;
    memset(m, 0, sizeof(Message));
    if (peer->read.used) {
        m->data = malloc(peer->read.used);
        if (m->data) {
            memcpy(m->data, peer->read.data, peer->read.used);
            m->sz = peer->read.used;
        }
    }
    m->peer_id = peer->id;
    m->peer_type = peer->type;
    peer->num_of_unresponded_messages_sent_to_main_thread++;
    talk_mutex(unlock);
    wakeup_main_thread(self);
}

static void
notify_on_peer_removal(ChildMonitor *self, const Peer *p) {
    ensure_space_for(self, messages, Message, self->messages_count + 16, messages_capacity, 16, true);
    Message *m = self->messages + self->messages_count++;
    memset(m, 0, sizeof(Message));
    m->peer_id = p->id;
    m->connection_closed = true;
    if (p->type == DOMAIN_PEER) m->peer_type = DOMAIN_PEER;
    else {
        m->peer_type = REMOTE_CONTROL_PEER;
        m->data = strdup("peer_death");
        if (m->data) m->sz = strlen("peer_death");
    }
}

static bool
has_complete_peer_command(Peer *peer) {
    peer->read.command_end = 0;
    if (peer->read.used > sizeof(KITTY_CMD_PREFIX) && memcmp(peer->read.data, KITTY_CMD_PREFIX, sizeof(KITTY_CMD_PREFIX) - 1) == 0) {
        for (size_t i = sizeof(KITTY_CMD_PREFIX) - 1; i < peer->read.used - 1; i++) {
            if (peer->read.data[i] == 0x1b && peer->read.data[i + 1] == '\\') {
                peer->read.command_end = i + 2;
                break;
            }
        }
    }
    return peer->read.command_end ? true : false;
}


static void
dispatch_peer_command(ChildMonitor *self, Peer *peer) {
    if (peer->read.command_end) {
        size_t used = peer->read.used;
        peer->read.used = peer->read.command_end;
        queue_peer_message(self, peer);
        peer->read.used = used;
        if (peer->read.used > peer->read.command_end) {
            peer->read.used -= peer->read.command_end;
            memmove(peer->read.data, peer->read.data + peer->read.command_end, peer->read.used);
        } else peer->read.used = 0;
        peer->read.command_end = 0;
    }
}

#define MAX_DOMAIN_MESSAGE_SIZE (64u * 1024u * 1024u)
#define DOMAIN_MESSAGE_HEADER_SIZE 4u

static bool
dispatch_domain_messages(ChildMonitor *self, Peer *peer) {
    size_t pos = 0;
    bool ok = true, queued = false;
    talk_mutex(lock);
    while (peer->read.used - pos >= DOMAIN_MESSAGE_HEADER_SIZE) {
        const uint8_t *h = (const uint8_t *)peer->read.data + pos;
        const size_t sz = ((size_t)h[0] << 24) | ((size_t)h[1] << 16) | ((size_t)h[2] << 8) | (size_t)h[3];
        if (!sz || sz > MAX_DOMAIN_MESSAGE_SIZE) {
            ok = false;
            break;
        }
        if (peer->read.used - pos - DOMAIN_MESSAGE_HEADER_SIZE < sz) break;
        if (!peer->close_requested) {
            ensure_space_for(self, messages, Message, self->messages_count + 16, messages_capacity, 16, true);
            Message *m = self->messages + self->messages_count++;
            *m = (Message){.peer_id = peer->id, .peer_type = peer->type, .sz = sz, .data = malloc(sz)};
            if (!m->data) fatal("Out of memory");
            memcpy(m->data, h + DOMAIN_MESSAGE_HEADER_SIZE, sz);
            queued = true;
        }
        pos += DOMAIN_MESSAGE_HEADER_SIZE + sz;
    }
    talk_mutex(unlock);
    peer->read.used -= pos;
    if (pos && peer->read.used) memmove(peer->read.data, peer->read.data + pos, peer->read.used);
    if (!peer->read.used && peer->read.capacity > 1024u * 1024u) {
        free(peer->read.data);
        peer->read.data = NULL;
        peer->read.capacity = 0;
    }
    if (queued) wakeup_main_thread(self);
    return ok;
}

static void
read_from_peer(ChildMonitor *self, Peer *peer) {
#define failed(msg)                                     \
    {                                                   \
        log_error("Reading from peer failed: %s", msg); \
        shutdown(peer->fd, SHUT_RD);                    \
        peer->read.finished = true;                     \
        return;                                         \
    }
    if (peer->read.used >= peer->read.capacity) {
        // The size of the messages of domains is checked when dispatching them
        if (peer->type != DOMAIN_PEER && peer->read.capacity >= 64 * 1024) failed("Ignoring too large message from peer");
        peer->read.capacity = MAX(8192u, peer->read.capacity * 2);
        peer->read.data = realloc(peer->read.data, peer->read.capacity);
        if (!peer->read.data) failed("Out of memory");
    }
    ssize_t n = recv(peer->fd, peer->read.data + peer->read.used, peer->read.capacity - peer->read.used, 0);
    // ECONNRESET is the daemon of a domain having gone away without reading everything we sent it
    if (n == 0 || (n < 0 && errno == ECONNRESET && peer->type == DOMAIN_PEER)) {
        peer->read.finished = true;
        shutdown(peer->fd, SHUT_RD);
        if (peer->type != DOMAIN_PEER) {
            while (has_complete_peer_command(peer)) dispatch_peer_command(self, peer);
            queue_peer_message(self, peer);
        }
        free(peer->read.data);
        peer->read.data = NULL;
        peer->read.used = 0;
        peer->read.capacity = 0;
    } else if (n < 0) {
        if (errno != EINTR && errno != EAGAIN && errno != EWOULDBLOCK) failed(strerror(errno));
    } else {
        peer->read.used += n;
        if (peer->type == DOMAIN_PEER) {
            if (!dispatch_domain_messages(self, peer)) failed("Invalid message size from the daemon of a domain");
        } else
            while (has_complete_peer_command(peer)) dispatch_peer_command(self, peer);
    }
#undef failed
}

static ssize_t
send_to_peer(Peer *peer) {
    if (!peer->fds_to_send.count) return send(peer->fd, peer->write.data, peer->write.used, MSG_NOSIGNAL);
    // An fd is sent with the first byte of the message it belongs to. Send at most one per call.
    const FdToSend *f = peer->fds_to_send.items;
    if (f->offset) return send(peer->fd, peer->write.data, f->offset, MSG_NOSIGNAL);
    const size_t sz = peer->fds_to_send.count > 1 ? f[1].offset : peer->write.used;
    struct iovec iov = {.iov_base = peer->write.data, .iov_len = sz};
    union {
        char buf[CMSG_SPACE(sizeof(int))];
        struct cmsghdr align;
    } control = {{0}};
    struct msghdr msg = {.msg_iov = &iov, .msg_iovlen = 1, .msg_control = control.buf, .msg_controllen = sizeof(control.buf)};
    struct cmsghdr *c = CMSG_FIRSTHDR(&msg);
    c->cmsg_level = SOL_SOCKET;
    c->cmsg_type = SCM_RIGHTS;
    c->cmsg_len = CMSG_LEN(sizeof(int));
    memcpy(CMSG_DATA(c), &f->fd, sizeof(int));
    ssize_t n = sendmsg(peer->fd, &msg, MSG_NOSIGNAL);
    if (n > 0) {
        int saved_errno = errno;
        safe_close(f->fd, __FILE__, __LINE__);
        remove_i_from_array(peer->fds_to_send.items, 0, peer->fds_to_send.count);
        errno = saved_errno;
    }
    return n;
}

static void
on_write_failure(Peer *peer) {
    discard_pending_writes(peer);
    peer->write.failed = true;
    // The daemon would never get the discarded messages, so the connection is of
    // no more use. Reading from it now ends, which causes it to be closed.
    if (peer->type == DOMAIN_PEER) shutdown(peer->fd, SHUT_RDWR);
}

static void
write_to_peer(Peer *peer) {
    talk_mutex(lock);
    ssize_t n = send_to_peer(peer);
    if (n == 0) {
        log_error("send() to peer failed to send any data");
        on_write_failure(peer);
    } else if (n < 0) {
        if (errno != EINTR && errno != EAGAIN && errno != EWOULDBLOCK) {
            // Losing the connection to a domain is not an error, it is connected to again
            if (peer->type != DOMAIN_PEER || (errno != EPIPE && errno != ECONNRESET))
                log_error("write() to peer socket failed with error: %s", strerror(errno));
            on_write_failure(peer);
        }
    } else {
        if ((size_t)n < peer->write.used) memmove(peer->write.data, peer->write.data + n, peer->write.used - n);
        peer->write.used -= n;
        for (size_t i = 0; i < peer->fds_to_send.count; i++) peer->fds_to_send.items[i].offset -= n;
    }
    talk_mutex(unlock);
}

static void
wakeup_talk_loop(bool in_signal_handler) {
    if (talk_thread_started) wakeup_loop(&talk_data.loop_data, in_signal_handler, "talk_loop");
}


static bool
peer_is_finished(const Peer *p) {
    // There is no point in writing to a daemon that is no longer there, but if writing
    // failed there can still be messages from it to read.
    if (p->type == DOMAIN_PEER) return p->read.finished || (p->close_requested && !p->write.used);
    return p->read.finished && !p->num_of_unresponded_messages_sent_to_main_thread && !p->write.used && !p->waiting_for_async_response;
}

static bool
prune_peers(ChildMonitor *self) {
    bool pruned = false;
    for (size_t idx = talk_data.num_peers; idx-- > 0;) {
        Peer *p = talk_data.peers + idx;
        if (peer_is_finished(p)) {
            notify_on_peer_removal(self, p);
            free_peer(p);
            remove_i_from_array(talk_data.peers, idx, talk_data.num_peers);
            pruned = true;
        }
    }
    return pruned;
}

static struct {
    size_t num;
    struct {
        int peer_fd, pipe_fd;
        PeerType type;
    } fds[16];
} peers_to_inject = {0};

static bool
add_peer_to_injection_queue(int peer_fd, int pipe_fd, PeerType type) {
    bool added = false;
    talk_mutex(lock);
    if (peers_to_inject.num < arraysz(peers_to_inject.fds)) {
        peers_to_inject.fds[peers_to_inject.num].peer_fd = peer_fd;
        peers_to_inject.fds[peers_to_inject.num].pipe_fd = pipe_fd;
        peers_to_inject.fds[peers_to_inject.num].type = type;
        peers_to_inject.num++;
        added = true;
    }
    talk_mutex(unlock);
    return added;
}

static void
simple_write_to_pipe(int fd, void *data, size_t sz) {
    // write a small amount of data to a pipe handling only EINTR
    while (true) {
        ssize_t ret = write(fd, data, sz);
        if (ret == -1 && errno == EINTR) continue;
        break;
    }
}

static void
flush_domain_peers(void) {
    // Requests to end programs are often followed by kitty quitting, so give
    // the daemons a chance to receive them.
    const monotonic_t deadline = monotonic() + ms_to_monotonic_t(500ll);
    for (size_t i = 0; i < talk_data.num_peers; i++) {
        Peer *p = talk_data.peers + i;
        if (p->type != DOMAIN_PEER || p->read.finished) continue;
        while (p->write.used) {
            const monotonic_t remaining = deadline - monotonic();
            if (remaining <= 0) return;
            PollFD pfd = {.fd = p->fd, .events = POLLOUT};
            int ret = poll(&pfd, 1, monotonic_t_to_ms(remaining) + 1);
            if (ret < 0 && errno != EINTR && errno != EAGAIN) break;
            if (ret > 0) write_to_peer(p);
        }
    }
}

static void *
talk_loop(void *data) {
    // The talk thread loop
    ChildMonitor *self = (ChildMonitor *)data;
    set_thread_name("KittyPeerMon");
    // talk_data.loop_data is initialized by the thread that spawns this one, before it is spawned (see inject_peer() and start())
    PollFD fds[PEER_LIMIT + 8] = {{0}};
    size_t num_listen_fds = 0, num_peer_fds = 0;
#define add_listener(which)                    \
    if (self->which > -1) {                    \
        fds[num_listen_fds].fd = self->which;  \
        fds[num_listen_fds++].events = POLLIN; \
    }
    add_listener(talk_fd);
    add_listener(listen_fd);
#undef add_listener
    fds[num_listen_fds].fd = talk_data.loop_data.wakeup_read_fd;
    fds[num_listen_fds++].events = POLLIN;

    while (LIKELY(!self->shutting_down)) {
        num_peer_fds = 0;
        bool need_to_wakup_main_loop = false;
        talk_mutex(lock);
        if (peers_to_inject.num) {
            for (size_t i = 0; i < peers_to_inject.num; i++) {
                id_type added_peer_id = add_peer(peers_to_inject.fds[i].peer_fd, peers_to_inject.fds[i].type);
                simple_write_to_pipe(peers_to_inject.fds[i].pipe_fd, &added_peer_id, sizeof(id_type));
                safe_close(peers_to_inject.fds[i].pipe_fd, __FILE__, __LINE__);
            }
            peers_to_inject.num = 0;
        }
        if (talk_data.num_peers > 0) {
            if (prune_peers(self)) need_to_wakup_main_loop = true;
            for (size_t i = 0; i < talk_data.num_peers; i++) {
                Peer *p = talk_data.peers + i;
                if (!p->read.finished || p->write.used) {
                    p->fd_array_idx = num_listen_fds + num_peer_fds++;
                    fds[p->fd_array_idx].fd = p->fd;
                    fds[p->fd_array_idx].revents = 0;
                    int flags = 0;
                    if (!p->read.finished) flags |= POLLIN;
                    if (p->write.used) flags |= POLLOUT;
                    fds[p->fd_array_idx].events = flags;
                } else p->fd_array_idx = 0;
            }
        }
        talk_mutex(unlock);
        if (need_to_wakup_main_loop) wakeup_main_thread(self);
        for (size_t i = 0; i < num_listen_fds; i++) fds[i].revents = 0;
        int ret = poll(fds, num_listen_fds + num_peer_fds, -1);
        if (ret > 0) {
            for (size_t i = 0; i < num_listen_fds - 1; i++) {
                if (fds[i].revents & POLLIN) {
                    const bool is_remote_control_peer = fds[i].fd == self->listen_fd;
                    const bool verify_peer_uid = is_remote_control_peer ? self->verify_listen_peer_uid : self->verify_talk_peer_uid;
                    if (!accept_peer(fds[i].fd, self->shutting_down, is_remote_control_peer, verify_peer_uid)) goto end;
                }
            }
            if (fds[num_listen_fds - 1].revents & POLLIN) {
                drain_fd(fds[num_listen_fds - 1].fd); // wakeup
            }
            for (size_t k = 0; k < talk_data.num_peers; k++) {
                Peer *p = talk_data.peers + k;
                if (p->fd_array_idx) {
                    if (fds[p->fd_array_idx].revents & POLLIN) read_from_peer(self, p);
                    if (fds[p->fd_array_idx].revents & POLLOUT) write_to_peer(p);
                    if (fds[p->fd_array_idx].revents & POLLHUP) {
                        // try to read and write nonetheless these functions will set the failed flags.
                        if (!p->read.finished) read_from_peer(self, p);
                        if (p->write.used) write_to_peer(p);
                    }
                    if (fds[p->fd_array_idx].revents & POLLNVAL) {
                        p->read.finished = true;
                        talk_mutex(lock);
                        p->write.failed = true;
                        discard_pending_writes(p);
                        talk_mutex(unlock);
                    }
                }
            }
        } else if (ret < 0) {
            if (errno != EAGAIN && errno != EINTR) perror("poll() on talk fds failed");
        }
    }
end:
    flush_domain_peers();
    free_loop_data(&talk_data.loop_data);
    talk_mutex(lock);
    for (size_t i = 0; i < talk_data.num_peers; i++) free_peer(talk_data.peers + i);
    free(talk_data.peers);
    talk_data.peers = NULL;
    talk_data.num_peers = talk_data.peers_capacity = 0;
    talk_mutex(unlock);
    return 0;
}

static void
queue_data_for_peer(Peer *peer, const char *msg, size_t msg_sz) {
    if (peer->write.capacity - peer->write.used < msg_sz) {
        void *data = realloc(peer->write.data, peer->write.capacity + msg_sz);
        if (data) {
            peer->write.data = data;
            peer->write.capacity += msg_sz;
        } else fatal("Out of memory");
    }
    if (msg_sz && msg) {
        memcpy(peer->write.data + peer->write.used, msg, msg_sz);
        peer->write.used += msg_sz;
    }
}

static Peer *
domain_peer_for_id(id_type peer_id) {
    for (size_t i = 0; i < talk_data.num_peers; i++) {
        Peer *p = talk_data.peers + i;
        if (p->id == peer_id) return p->type == DOMAIN_PEER && !p->close_requested && !p->write.failed && !p->read.finished ? p : NULL;
    }
    return NULL;
}

static bool
send_message_to_domain(id_type peer_id, const char *msg, size_t sz, int fd) {
    const uint8_t header[DOMAIN_MESSAGE_HEADER_SIZE] = {(sz >> 24) & 0xff, (sz >> 16) & 0xff, (sz >> 8) & 0xff, sz & 0xff};
    talk_mutex(lock);
    Peer *peer = domain_peer_for_id(peer_id);
    if (peer) {
        if (fd > -1) {
            ensure_space_for(&peer->fds_to_send, items, FdToSend, peer->fds_to_send.count + 1, capacity, 4, false);
            peer->fds_to_send.items[peer->fds_to_send.count++] = (FdToSend){.fd = fd, .offset = peer->write.used};
        }
        queue_data_for_peer(peer, (const char *)header, sizeof(header));
        queue_data_for_peer(peer, msg, sz);
    }
    talk_mutex(unlock);
    if (peer) wakeup_talk_loop(false);
    else if (fd > -1) safe_close(fd, __FILE__, __LINE__);
    return peer != NULL;
}

static bool
close_connection_to_domain(id_type peer_id) {
    talk_mutex(lock);
    Peer *peer = domain_peer_for_id(peer_id);
    if (peer) peer->close_requested = true;
    talk_mutex(unlock);
    if (peer) wakeup_talk_loop(false);
    return peer != NULL;
}

static void
send_response_to_peer(id_type peer_id, const char *msg, size_t msg_sz, bool is_async_response) {
    bool wakeup = false;
    talk_mutex(lock);
    for (size_t i = 0; i < talk_data.num_peers; i++) {
        Peer *peer = talk_data.peers + i;
        if (peer->id == peer_id) {
            peer->waiting_for_async_response = is_async_response;
            if (peer->num_of_unresponded_messages_sent_to_main_thread) peer->num_of_unresponded_messages_sent_to_main_thread--;
            if (!peer->write.failed) queue_data_for_peer(peer, msg, msg_sz);
            wakeup = true;
            break;
        }
    }
    talk_mutex(unlock);
    if (wakeup) wakeup_talk_loop(false);
}

// }}}

// Boilerplate {{{
static PyMethodDef methods[] = {
    METHOD(add_child, METH_VARARGS) METHOD(num_of_free_child_slots, METH_NOARGS) METHOD(inject_peer, METH_VARARGS) METHOD(fail_next_accepts, METH_O)
        METHOD(needs_write, METH_VARARGS) METHOD(needs_write_reply, METH_VARARGS) METHOD(start, METH_NOARGS) METHOD(wakeup, METH_NOARGS)
            METHOD(shutdown_monitor, METH_NOARGS) METHOD(main_loop, METH_NOARGS) METHOD(mark_for_close, METH_VARARGS) METHOD(resize_pty, METH_VARARGS)
                METHODB(handled_signals, METH_NOARGS),
    METHOD(set_wakeup_fd, METH_VARARGS) METHOD(parse_input_once, METH_NOARGS){"set_iutf8_winid", (PyCFunction)pyset_iutf8, METH_VARARGS, ""},
    {NULL} /* Sentinel */
};


PyTypeObject ChildMonitor_Type = {
    PyVarObject_HEAD_INIT(NULL, 0).tp_name = "fast_data_types.ChildMonitor",
    .tp_basicsize = sizeof(ChildMonitor),
    .tp_dealloc = (destructor)dealloc,
    .tp_flags = Py_TPFLAGS_DEFAULT,
    .tp_doc = "ChildMonitor",
    .tp_methods = methods,
    .tp_new = new_childmonitor_object,
};


static PyObject *
safe_pipe(PyObject *self UNUSED, PyObject *args) {
    int nonblock = 1;
    if (!PyArg_ParseTuple(args, "|p", &nonblock)) return NULL;
    int fds[2] = {0};
    if (!self_pipe(fds, nonblock)) return PyErr_SetFromErrno(PyExc_OSError);
    return Py_BuildValue("ii", fds[0], fds[1]);
}

static PyObject *
cocoa_set_menubar_title(PyObject *self UNUSED, PyObject *args UNUSED) {
#ifdef __APPLE__
    PyObject *title = NULL;
    if (!PyArg_ParseTuple(args, "U", &title)) return NULL;
    change_menubar_title(title);
#endif
    Py_RETURN_NONE;
}

static PyObject *
send_data_to_peer(PyObject *self UNUSED, PyObject *args) {
    char *msg;
    Py_ssize_t sz;
    unsigned long long peer_id;
    int is_async_response = 0;
    if (!PyArg_ParseTuple(args, "Ks#|p", &peer_id, &msg, &sz, &is_async_response)) return NULL;
    send_response_to_peer(peer_id, msg, sz, is_async_response);
    Py_RETURN_NONE;
}

static PyObject *
pysend_message_to_domain(PyObject *self UNUSED, PyObject *args) {
    Py_buffer msg;
    unsigned long long peer_id;
    int fd = -1;
    if (!PyArg_ParseTuple(args, "Ky*|i", &peer_id, &msg, &fd)) return NULL;
    PyObject *ans = NULL;
    if (msg.len < 1 || (size_t)msg.len > MAX_DOMAIN_MESSAGE_SIZE) {
        if (fd > -1) safe_close(fd, __FILE__, __LINE__);
        PyErr_Format(PyExc_ValueError, "Invalid size for a message to a domain: %zd", msg.len);
    } else ans = Py_NewRef(send_message_to_domain(peer_id, msg.buf, msg.len, fd) ? Py_True : Py_False);
    PyBuffer_Release(&msg);
    return ans;
}

static PyObject *
peer_uid(PyObject *self UNUSED, PyObject *args) {
#define peer_uid_doc "peer_uid(fd) -> The effective uid of the process at the other end of a UNIX socket"
    int fd;
    if (!PyArg_ParseTuple(args, "i", &fd)) return NULL;
    uid_t uid;
    gid_t gid;
    if (!get_peer_credentials(fd, &uid, &gid)) return PyErr_SetFromErrno(PyExc_OSError);
    return PyLong_FromUnsignedLong(uid);
}

static PyObject *
pyclose_connection_to_domain(PyObject *self UNUSED, PyObject *args) {
    unsigned long long peer_id;
    if (!PyArg_ParseTuple(args, "K", &peer_id)) return NULL;
    return Py_NewRef(close_connection_to_domain(peer_id) ? Py_True : Py_False);
}

static PyObject *
is_render_in_progress(PyObject *self UNUSED, PyObject *args UNUSED) {
    if (atomic_load(&render_in_progress)) Py_RETURN_TRUE;
    Py_RETURN_FALSE;
}

static PyObject *
simulate_cursor_trail_tab_switch(PyObject *self UNUSED, PyObject *args) {
    Screen *before, *after;
    unsigned int column;
    if (!PyArg_ParseTuple(args, "O!O!I", &Screen_Type, &before, &Screen_Type, &after, &column)) return NULL;
    OSWindow os_window = {.viewport_width = 800, .viewport_height = 600, .is_focused = true};
    Window old_window = {.id = 1, .render_data = {.screen = before}};
    Window new_window = {.id = 2, .render_data = {.screen = after}};
    CursorTrail old_tab_trail = {0}, trail;
    monotonic_t now = monotonic() + s_to_monotonic_t(1);
    collect_cursor_info(&before->cursor_render_info, &old_window, now, &os_window);
    update_cursor_trail(&old_tab_trail, &old_window, now, &os_window);

    now += s_to_monotonic_t(1);
    carry_cursor_trail_to_tab(&trail, &old_tab_trail);
    collect_cursor_info(&after->cursor_render_info, &new_window, now, &os_window);
    update_cursor_trail(&trail, &new_window, now, &os_window);
    const bool moved_on_switch = trail.target_updated;

    now += s_to_monotonic_t(1);
    update_cursor_trail(&trail, &new_window, now, &os_window);
    after->parsing_at = now;
    screen_cursor_position(after, after->cursor->y + 1, column);
    now += ms_to_monotonic_t(16);
    collect_cursor_info(&after->cursor_render_info, &new_window, now, &os_window);
    update_cursor_trail(&trail, &new_window, now, &os_window);
    return PyTuple_Pack(3, moved_on_switch ? Py_True : Py_False, trail.target_updated ? Py_True : Py_False, trail.needs_render ? Py_True : Py_False);
}

static PyMethodDef module_methods[] = {
    METHODB(safe_pipe, METH_VARARGS),
    METHODB(is_render_in_progress, METH_NOARGS),
    METHODB(capture_offscreen, METH_VARARGS),
    METHODB(simulate_cursor_trail_tab_switch, METH_VARARGS),
    {"add_timer", (PyCFunction)add_python_timer, METH_VARARGS, ""},
    {"remove_timer", (PyCFunction)remove_python_timer, METH_VARARGS, ""},
    METHODB(monitor_pid, METH_VARARGS),
    {"report_reaped_pids", (PyCFunction)py_report_reaped_pids, METH_NOARGS, ""},
    METHODB(send_data_to_peer, METH_VARARGS),
    {"send_message_to_domain", pysend_message_to_domain, METH_VARARGS, ""},
    METHODB(peer_uid, METH_VARARGS),
    {"close_connection_to_domain", pyclose_connection_to_domain, METH_VARARGS, ""},
    METHODB(cocoa_set_menubar_title, METH_VARARGS),
    METHODB(mask_kitty_signals_process_wide, METH_NOARGS),
    {"sigqueue", (PyCFunction)sig_queue, METH_VARARGS, ""},
    {NULL} /* Sentinel */
};

bool
init_child_monitor(PyObject *module) {
    if (PyType_Ready(&ChildMonitor_Type) < 0) return false;
    if (PyModule_AddObject(module, "ChildMonitor", (PyObject *)&ChildMonitor_Type) != 0) return false;
    Py_INCREF(&ChildMonitor_Type);
    if (PyModule_AddFunctions(module, module_methods) != 0) return false;
#ifdef NO_SIGQUEUE
    PyModule_AddIntConstant(module, "has_sigqueue", 0);
#else
    PyModule_AddIntConstant(module, "has_sigqueue", 1);
#endif
    return true;
}

// }}}
