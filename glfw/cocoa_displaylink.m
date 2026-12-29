/*
 * cocoa_displaylink.m
 * Copyright (C) 2024 Kovid Goyal <kovid at kovidgoyal.net>
 *
 * Distributed under terms of the GPL3 license.
 */

// Render frames are paced using CADisplayLink, obtained via
// [NSScreen displayLinkWithTarget:selector:]. AppKit holds back all events till the
// next frame while a CADisplayLink runs on the main run loop so the links run on
// their own thread. It only records that a frame is due in the GLFWDisplayLinkTarget of the link and signals the main
// thread, everything else here runs on the main thread, without locking.

#include "internal.h"
#include <QuartzCore/QuartzCore.h>
#include <pthread.h>
#include <stdatomic.h>

#define DISPLAY_LINK_SHUTDOWN_CHECK_INTERVAL s_to_monotonic_t(30ll)
#define MAX_NUM_OF_DISPLAYS 256
// Anything committed well before the next refresh is shown at the same time, so frames are delivered this long after a
// refresh, for them to include more recent input and output.
#define MAX_FRAME_DELAY (4 * MONOTONIC_T_1e6)

// The state shared with the display link thread. Every link has its own, as a link can still fire after it was replaced.
// CADisplayLink retains its target.
@interface GLFWDisplayLinkTarget : NSObject {
  @public
    // Whether to deliver frames right after a refresh
    atomic_bool no_delay;
    // When the last refresh happened, set before frame_period
    _Atomic(monotonic_t) refreshed_at;
    // The refresh period when there is a frame the main thread has not handled, otherwise zero
    _Atomic(monotonic_t) frame_period;
  @private
    // Used only in the display link thread
    CFRunLoopTimerRef timer;
    monotonic_t period;
}
- (void)displayLinkFired:(CADisplayLink *)sender;
- (void)deliverFrame;
- (void)stop;
@end

typedef struct _GLFWDisplayLinkNS {
    CADisplayLink *displayLink;
    GLFWDisplayLinkTarget *target;
    CGDirectDisplayID displayID;
    monotonic_t lastRenderFrameRequestedAt, first_unserviced_render_frame_request_at;
    // Whether the link being stuck has been reported since it last delivered a frame
    bool stuck_reported;
} _GLFWDisplayLinkNS;

static struct {
    _GLFWDisplayLinkNS entries[MAX_NUM_OF_DISPLAYS];
    size_t count;
} displayLinks = {0};

// Never released as the display link thread can signal it at any time
static CFRunLoopSourceRef frame_source = NULL;
static CFRunLoopRef link_run_loop = NULL;

static void _glfwDispatchRenderFrame(CGDirectDisplayID displayID, monotonic_t period, monotonic_t refreshed_at);

static void
frame_source_perform(void *info UNUSED) {
    // Callbacks can change the number of entries
    for (size_t i = 0; i < displayLinks.count; i++) {
        _GLFWDisplayLinkNS *dl = &displayLinks.entries[i];
        const monotonic_t period = dl->target ? atomic_exchange(&dl->target->frame_period, 0) : 0;
        if (period && dl->first_unserviced_render_frame_request_at) _glfwDispatchRenderFrame(dl->displayID, period, atomic_load(&dl->target->refreshed_at));
    }
}

static void *
display_link_thread(void *started) {
    pthread_setname_np("KittyDisplayLink");
    pthread_set_qos_class_self_np(QOS_CLASS_USER_INTERACTIVE, 0);
    @autoreleasepool {
        // Without a port the run loop exits when there are no links
        [[NSRunLoop currentRunLoop] addPort:[NSMachPort port] forMode:NSDefaultRunLoopMode];
        link_run_loop = CFRunLoopGetCurrent();
    }
    dispatch_semaphore_signal((dispatch_semaphore_t)started);
    while (true) {
        // Returns after every frame, which drains the pool
        @autoreleasepool {
            CFRunLoopRunInMode(kCFRunLoopDefaultMode, 1e9, true);
        }
    }
}

static bool
start_display_link_thread(void) {
    if (link_run_loop) return true;
    dispatch_semaphore_t started = dispatch_semaphore_create(0);
    pthread_t thread;
    const int ret = pthread_create(&thread, NULL, display_link_thread, started);
    if (ret == 0) {
        pthread_detach(thread);
        dispatch_semaphore_wait(started, DISPATCH_TIME_FOREVER);
        CFRunLoopSourceContext ctx = {.perform = frame_source_perform};
        frame_source = CFRunLoopSourceCreate(kCFAllocatorDefault, 0, &ctx);
        // Use common modes so that frames are delivered during live resize and modal loops
        CFRunLoopAddSource(CFRunLoopGetMain(), frame_source, kCFRunLoopCommonModes);
    } else _glfwInputError(GLFW_PLATFORM_ERROR, "Failed to start the display link thread: %s", strerror(ret));
    dispatch_release(started);
    return ret == 0;
}

static void
run_on_display_link_thread(void (^block)(void)) {
    CFRunLoopPerformBlock(link_run_loop, kCFRunLoopDefaultMode, block);
    CFRunLoopWakeUp(link_run_loop);
}

static void
delay_timer_fired(CFRunLoopTimerRef timer UNUSED, void *target) {
    [(GLFWDisplayLinkTarget *)target deliverFrame];
}

@implementation GLFWDisplayLinkTarget
- (void)displayLinkFired:(CADisplayLink *)sender {
    period = MAX(1, s_double_to_monotonic_t(sender.targetTimestamp - sender.timestamp));
    atomic_store(&refreshed_at, monotonic());
    if (!atomic_load(&no_delay)) {
        const CFTimeInterval deliver_at = sender.timestamp + monotonic_t_to_s_double(MIN(MAX_FRAME_DELAY, period / 2));
        const CFTimeInterval delay = deliver_at - CACurrentMediaTime();
        if (delay > 0) {
            // Use a timer rather than sleeping as that would delay the frames of other displays
            const CFAbsoluteTime fire_at = CFAbsoluteTimeGetCurrent() + delay;
            if (timer) CFRunLoopTimerSetNextFireDate(timer, fire_at);
            else {
                // It repeats so that it remains valid after firing
                CFRunLoopTimerContext ctx = {.info = self};
                timer = CFRunLoopTimerCreate(kCFAllocatorDefault, fire_at, 1e9, 0, 0, delay_timer_fired, &ctx);
                CFRunLoopAddTimer(CFRunLoopGetCurrent(), timer, kCFRunLoopDefaultMode);
            }
            return;
        }
    }
    [self deliverFrame];
}

- (void)deliverFrame {
    atomic_store(&frame_period, period);
    CFRunLoopSourceSignal(frame_source);
    CFRunLoopWakeUp(CFRunLoopGetMain());
}

// The timer does not retain its target so this must be called before releasing it
- (void)stop {
    if (timer) {
        CFRunLoopTimerInvalidate(timer);
        CFRelease(timer);
        timer = NULL;
    }
}
@end

static NSScreen *
screen_for_display_id(CGDirectDisplayID displayID) {
    for (NSScreen *screen in [NSScreen screens]) {
        NSNumber *n = [screen deviceDescription][@"NSScreenNumber"];
        if (n && [n unsignedIntValue] == displayID) return screen;
    }
    return nil;
}

static void
create_display_link(_GLFWDisplayLinkNS *entry) {
    entry->displayLink = nil;
    @autoreleasepool {
        NSScreen *screen = screen_for_display_id(entry->displayID);
        if (!screen || !start_display_link_thread()) return;
        GLFWDisplayLinkTarget *target = [[GLFWDisplayLinkTarget alloc] init];
        CADisplayLink *link = [screen displayLinkWithTarget:target selector:@selector(displayLinkFired:)];
        if (!link) {
            [target release];
            return;
        }
        link.paused = YES;
        run_on_display_link_thread(^{ [link addToRunLoop:[NSRunLoop currentRunLoop] forMode:NSDefaultRunLoopMode]; });
        entry->displayLink = [link retain];
        entry->target = target;
    }
}

static void
link_start(CADisplayLink *link) {
    link.paused = NO;
}

static void
link_stop(CADisplayLink *link) {
    link.paused = YES;
}

static bool
link_is_running(CADisplayLink *link) {
    return !link.paused;
}

// Remove the link from the run loop and release the reference owned by an entry
static void
destroy_display_link(_GLFWDisplayLinkNS *entry) {
    CADisplayLink *link = entry->displayLink;
    GLFWDisplayLinkTarget *target = entry->target;
    entry->displayLink = nil;
    entry->target = nil;
    if (link) {
        // On its thread so that it happens after the link is added to the run loop
        run_on_display_link_thread(^{
          [link invalidate];
          [link release];
          [target stop];
          [target release];
        });
    }
}

static CGDirectDisplayID
displayIDForWindow(_GLFWwindow *w) {
    NSWindow *nw = w->ns.object;
    NSDictionary *dict = [nw.screen deviceDescription];
    NSNumber *displayIDns = dict[@"NSScreenNumber"];
    if (displayIDns) return [displayIDns unsignedIntValue];
    return (CGDirectDisplayID)-1;
}

void
_glfwClearDisplayLinks(void) {
    for (size_t i = 0; i < displayLinks.count; i++) {
        _GLFWDisplayLinkNS *entry = &displayLinks.entries[i];
        destroy_display_link(entry);
        entry->displayID = (CGDirectDisplayID)0;
        entry->lastRenderFrameRequestedAt = 0;
        entry->first_unserviced_render_frame_request_at = 0;
    }
    displayLinks.count = 0;
}

unsigned
_glfwCreateDisplayLink(CGDirectDisplayID displayID) {
    for (unsigned i = 0; i < displayLinks.count; i++) {
        if (displayLinks.entries[i].displayID == displayID) return i;
    }
    if (displayLinks.count >= MAX_NUM_OF_DISPLAYS) {
        _glfwInputError(GLFW_PLATFORM_ERROR, "Too many monitors cannot create display link");
        return displayLinks.count;
    }
    unsigned idx = displayLinks.count++;
    _GLFWDisplayLinkNS *entry = &displayLinks.entries[idx];
    memset(entry, 0, sizeof(entry[0]));
    entry->displayID = displayID;
    create_display_link(entry);
    return idx;
}

static unsigned long long display_link_shutdown_timer = 0;

static void
_glfwShutdownDisplayLinks(unsigned long long timer_id UNUSED, void *user_data UNUSED) {
    display_link_shutdown_timer = 0;
    for (size_t i = 0; i < displayLinks.count; i++) {
        _GLFWDisplayLinkNS *dl = &displayLinks.entries[i];
        dl->lastRenderFrameRequestedAt = 0;
        dl->first_unserviced_render_frame_request_at = 0;
        if (dl->displayLink) link_stop(dl->displayLink);
    }
}

void
_glfwRequestRenderFrame(_GLFWwindow *w, bool without_delay) {
    CGDirectDisplayID displayID = displayIDForWindow(w);
    if (display_link_shutdown_timer) {
        _glfwPlatformUpdateTimer(display_link_shutdown_timer, DISPLAY_LINK_SHUTDOWN_CHECK_INTERVAL, true);
    } else {
        display_link_shutdown_timer = _glfwPlatformAddTimer(DISPLAY_LINK_SHUTDOWN_CHECK_INTERVAL, false, _glfwShutdownDisplayLinks, NULL, NULL);
    }
    monotonic_t now = glfwGetTime();
    bool found_display_link = false;
    for (size_t i = 0; i < displayLinks.count; i++) {
        _GLFWDisplayLinkNS *dl = &displayLinks.entries[i];
        if (dl->displayID == displayID) {
            found_display_link = true;
            // NSScreen may not have been available when the link was first
            // created, for example, if AppKit had not yet caught up with a
            // display configuration change, so try again.
            if (!dl->displayLink) create_display_link(dl);
            monotonic_t first_unserviced = dl->first_unserviced_render_frame_request_at;
            const bool had_requests = first_unserviced != 0;
            dl->lastRenderFrameRequestedAt = now;
            if (!first_unserviced) {
                dl->first_unserviced_render_frame_request_at = now;
                first_unserviced = now;
            }
            if (dl->displayLink) {
                // The windows on a display share its frames so delay them only if none of the waiting windows needs them early
                atomic_store(&dl->target->no_delay, without_delay || (had_requests && atomic_load(&dl->target->no_delay)));
                if (!link_is_running(dl->displayLink)) link_start(dl->displayLink);
                else if (now - first_unserviced > s_to_monotonic_t(1ll)) {
                    dl->first_unserviced_render_frame_request_at = now;
                    destroy_display_link(dl);
                    create_display_link(dl);
                    if (dl->displayLink) link_start(dl->displayLink);
                    // The link is recreated every second while stuck, which can be for long
                    // periods, for example, while the display is asleep, so report it only once
                    if (!dl->stuck_reported) {
                        dl->stuck_reported = true;
                        _glfwInputError(GLFW_PLATFORM_ERROR, "Display link stuck possibly because of sleep/screensaver + Apple's incompetence, recreating.");
                    }
                }
            }
        } else if (dl->displayLink && dl->lastRenderFrameRequestedAt && now - dl->lastRenderFrameRequestedAt >= DISPLAY_LINK_SHUTDOWN_CHECK_INTERVAL) {
            dl->lastRenderFrameRequestedAt = 0;
            dl->first_unserviced_render_frame_request_at = 0;
            link_stop(dl->displayLink);
        }
    }
    if (!found_display_link) {
        unsigned idx = _glfwCreateDisplayLink(displayID);
        if (idx < displayLinks.count) {
            _GLFWDisplayLinkNS *dl = &displayLinks.entries[idx];
            dl->lastRenderFrameRequestedAt = now;
            dl->first_unserviced_render_frame_request_at = now;
            if (dl->displayLink) {
                atomic_store(&dl->target->no_delay, without_delay);
                if (!link_is_running(dl->displayLink)) link_start(dl->displayLink);
            }
        }
    }
}

static bool
has_pending_render_frame_request(CGDirectDisplayID displayID) {
    for (_GLFWwindow *w = _glfw.windowListHead; w; w = w->next) {
        if (w->ns.renderFrameRequested && displayID == displayIDForWindow(w)) return true;
    }
    return false;
}

static void
_glfwDispatchRenderFrame(CGDirectDisplayID displayID, monotonic_t period, monotonic_t refreshed_at) {
    // Reset before calling the callbacks so that any render frame requests
    // they make are tracked as unserviced.
    for (size_t i = 0; i < displayLinks.count; i++) {
        if (displayLinks.entries[i].displayID == displayID) {
            displayLinks.entries[i].first_unserviced_render_frame_request_at = 0;
            displayLinks.entries[i].stuck_reported = false;
        }
    }
    for (_GLFWwindow *w = _glfw.windowListHead; w; w = w->next) {
        // Frames are delivered a while after the refresh, a window drawn in between has to wait for the next one, as
        // otherwise two of its frames would be drawn for the same refresh
        if (w->ns.renderFrameRequested && w->ns.lastDrawnAt < refreshed_at && displayID == displayIDForWindow(w)) {
            w->ns.renderFrameRequested = false;
            w->ns.framePeriod = period;
            w->ns.renderFrameCallback((GLFWwindow *)w);
        }
    }
    for (size_t i = 0; i < displayLinks.count; i++) {
        _GLFWDisplayLinkNS *dl = &displayLinks.entries[i];
        if (dl->displayID != displayID) continue;
        if (has_pending_render_frame_request(displayID)) {
            // Includes the windows that were not given this frame
            if (!dl->first_unserviced_render_frame_request_at) dl->first_unserviced_render_frame_request_at = glfwGetTime();
        } else if (dl->displayLink && link_is_running(dl->displayLink)) {
            link_stop(dl->displayLink);
            dl->lastRenderFrameRequestedAt = 0;
        }
    }
}
